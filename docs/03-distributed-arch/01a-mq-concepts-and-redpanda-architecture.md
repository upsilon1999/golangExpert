# 01a — 消息队列零基础完全精讲：核心价值、Kafka/Redpanda 架构模型与 Console 可视化实战

> **所属阶段**：Stage 3A（上）— 消息队列零基础入门与架构本质  
> **建议学习时长**：3.5 ~ 4.5 小时  
> **前置阅读**：
> - [FlashFlow V1 压测打爆与瓶颈诊断报告](../../projects/02-flashflow/docs/v1-loadtest-postmortem.md)（强烈建议先看：亲眼感受同步架构的物理极限）
> - [`infra/` — 本机 Docker 基础设施底座与零基础操作指南](../../infra/README.md)
> - [06a — Channel 基础与 `select` 多路复用](../01-go-internals/06a-channel-basics-and-select.md)  
> **下一篇**：[01b — MQ 工程可靠性、消费者幂等性、死信队列与 `twmb/franz-go` 生产实战](./01b-mq-reliability-idempotency-and-franz-go.md)  
> **配套实验**：[Mini-Lab 1 — Redpanda 从零到一：分区路由、Rebalance、幂等去重与 DLQ 实战](./labs/lab01-redpanda-zero-to-one/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够结合 `FlashFlow V1` 的压测崩盘数据，说清**“为什么进程内 Go `channel` 或 `go func()` 替代不了独立消息队列”**，并精准讲出 MQ 的三大核心价值：**削峰填谷、服务解耦、异步提速**。
- [ ] 彻底打破“消息队列就是读一条删一条的数组”的错误直觉，能够用**追加只读日志（Append-Only Log）**的心智画清 **Broker、Topic、Partition、Offset、Consumer Group、Lag** 的关系。
- [ ] 能够准确推演 **Partition 数量与 Consumer 实例数量**的映射规则（为什么“3 个分区开 5 个同组消费者”会有 2 个空转？为什么不同组能实现一对多广播？），并讲清 **Rebalance（重平衡）** 的触发时机与代价。
- [ ] 能够在本机启动 `gx-redpanda` 与 `gx-redpanda-console`，用 `rpk` 发消息并在浏览器 **[http://localhost:8085](http://localhost:8085)** 中亲眼观察 Topic、Partition、Offset 与 Consumer Lag 的实时变化。

---

## 2. TS / Python / Go `channel` 心智对照（从你已知的世界切入）

> **一句话建立直觉**：做前端时，你熟悉浏览器里“点击按钮触发自定义事件 `EventEmitter`”，或者写 Go 时用带缓冲的 `ch := make(chan Order, 1000)` 把任务交给后台 Goroutine 异步执行。  
> **消息队列（Message Queue，简称 MQ）**本质上就是一台**独立部署在进程之外、把所有事件持久化落盘、支持多台后端服务器共同读写、并且断电重启绝不丢单的“工业级分布式排队叫号机”**！

很多前端工程师刚学后端时，第一反应往往是：“我在 Go 里开一个 `make(chan Order, 10000)` 加 `go func()` 后台写库不也能异步吗？干嘛要多装一套 Redpanda / Kafka？”

请看下面这张直击本质的四维对比表：

| 维度 | JS `EventEmitter` / `setTimeout` | Go 进程内 `chan` + Worker Pool | 独立消息队列（Redpanda / Kafka） |
| :--- | :--- | :--- | :--- |
| **存放在哪？** | 当前 Node.js / 浏览器进程内存 | 当前 Go 进程堆内存 | **独立中间件服务器的磁盘（持久化日志文件）** |
| **进程崩溃 / 发版重启** | 队列里未处理的任务**瞬间蒸发** | 哪怕写了优雅停机，遇 OOM Kill（内存超限被系统强杀）或断电**依然全部丢失** | **毫发无损！** 业务服务重启后从上次进度（Offset）继续接着消费 |
| **面对 10x 突发洪峰** | 单机内存直接爆掉（OOM 崩溃） | 缓冲一满就阻塞 HTTP 请求，或无限开协程撑爆内存 | **磁盘容量以 TB 计**，轻松把几百万条突发请求先平缓接住，下游按舒服的速度慢慢消化 |
| **跨服务一对多通知** | 仅限同一进程内的监听器 | 仅限同一 Go 程序内部 Goroutine | **天然跨进程、跨语言广播**：订单服务发 1 条事件，短信服务、积分服务、数据分析服务各自独立消费互不干扰 |
| **历史消息回溯** | 读完/触发完即消失，无法重放 | `<-ch` 取出后立刻从通道消失 | **保留期（如 7 天）内永不因读取而删除**！新上线一个风控服务，可以从 3 天前的历史订单开始重新回放消费 |

> **关键认知切换**：
> - `Go channel` 解决的是**“同一个 Go 进程内部 Goroutine 之间的通信与协作”**；
> - **消息队列（MQ）**解决的是**“跨进程、跨服务、需要持久化不丢数据、且面对突发洪峰必须抗压解耦的异步通信”**。两者不是替代关系，而是不同层次的武器。

---

## 3. 核心原理深度剖析

### 3.1 为什么同步调用扛不住流量？（从 `FlashFlow V1` 的真实痛点出发）

先回忆一下我们在上一节 [`FlashFlow V1` 压测诊断报告](../../projects/02-flashflow/docs/v1-loadtest-postmortem.md) 中亲眼看到的惨烈现场：

1. 当用户在秒杀页面狂点“立即抢购”按钮时，80 个并发 HTTP 请求瞬间砸向 Gin 单体；
2. 哪怕订单下单流程里只有 `30ms` 的耗时操作（例如扣库存 + 写订单 + 算积分 + 通知物流），由于所有操作都绑在**同步 HTTP 请求链条和数据库行锁**里，整台服务的吞吐量直接暴跌到 **84 RPS**，P95 延迟飙升到 **1.52 秒**，**84 个用户直接收到 `503 DB_OVERLOADED`**！
3. 更糟的是：如果下单成功后需要同步调用“短信服务 + 积分服务 + 推荐系统”，只要其中**任何一个非核心下游挂掉或慢 3 秒**，整条下单接口都会跟着雪崩拖垮！

```mermaid
flowchart LR
    subgraph Sync["❌ 痛点：纯同步调用链（牵一发而动全身）"]
        U1["1000 并发秒杀请求"] --> API1["Order API"]
        API1 -- "同步等待 DB 行锁" --> DB1[("PostgreSQL<br/>连接池打爆 503!")]
        API1 -- "同步 HTTP (慢 2s)" --> SMS1["短信服务"]
        API1 -- "同步 HTTP (挂了!)" --> PTS1["积分服务"]
    end

    subgraph Async["✅ 解法：引入消息队列（排队叫号机）"]
        U2["1000 并发秒杀请求"] --> API2["Order API<br/>极速校验 + 写入 MQ<br/>(< 15ms 返回: 排队受理中)"]
        API2 -- "顺序追加写盘" --> MQ[("Redpanda / Kafka<br/>持久化消息通道")]
        MQ -. "按数据库舒适速率拉取" .-> C1["订单落库 Consumer"]
        MQ -. "独立订阅 互不影响" .-> C2["短信服务 Consumer"]
        MQ -. "挂了恢复后补消费" .-> C3["积分服务 Consumer"]
        C1 --> DB2[("PostgreSQL<br/>平稳低水位运行")]
    end
```

把上面这张图抽象成后端架构师嘴里常说的 **MQ 三大核心价值**，其实极其朴素：

1. **削峰填谷（Traffic Peak Shaving）—— 像水库大坝拦住山洪**
   - 平时每秒 50 单，双十一零点瞬间涌来每秒 5,000 单。PostgreSQL 每秒最多稳稳吃下 300 单。
   - 没有 MQ 时，5,000 单直接把数据库冲垮；有了 MQ 这座“蓄水大坝”，API 层用极高吞吐把 5,000 单快速写进 MQ（返回前端“抢购请求已受理，请稍候查看结果”），后台消费者以数据库最舒服的 **300 单/秒** 匀速开闸放水落库。洪峰 10 秒就过去了，1 分钟内全量消化完毕，**系统零崩溃、用户零丢单**！
2. **异步提速（Asynchronous Processing）—— 像奶茶店“先给小票，后台现做”**
   - 前端发请求时，用户真正关心的是“我抢到资格没有”，根本不需要干等后端发完短信、算完积分、生成电子发票才把 HTTP 响应吐回来。
   - 非核心链路全部通过发一条消息丢给后台异步做，主接口响应时间直接从 `800ms` 砍到 `20ms`。
3. **系统解耦（Decoupling）—— 发布者根本不需要知道谁在听**
   - 以前每新增一个下游业务（比如运营突然说“下单后还要给 BI 报表发一份、给风控发一份”），订单服务都要改代码、加 HTTP Client、配超时和重试、重新发版。
   - 引入 MQ 后，订单服务只管往 `order.created` 这个频道发一条标准化事件，未来新来 10 个下游系统，只要自己去订阅这个频道即可，**订单服务一行代码都不用改**！

---

### 3.2 颠覆直觉：Kafka / Redpanda 不是“弹出即删的数组”，而是“带页码的追加日志”

在进入术语前，先回答一个初学者最高频的疑问：**为什么本课程一会儿说 Kafka，一会儿说 Redpanda？**

- **Apache Kafka** 是云原生和互联网后端事实上的分布式消息/事件流标准协议与生态霸主。但原版 Kafka 基于 Java（JVM），本机启动配置繁琐、吃内存，且原生不带可视化管理后台，零基础学员极易卡死在环境搭建。
- **Redpanda** 是用 C++ 重写的现代消息引擎，**在网络协议层 100% 兼容 Kafka**！这意味着：
  - 你在本机用 Go 的 Kafka 客户端（`twmb/franz-go`）写的代码、学到的所有概念（Topic / Partition / Offset / Consumer Group / Rebalance），**明天去大厂连真正的 Apache Kafka 集群，代码一行不用改，知识 100% 直接复用**！
  - 同时它单个轻量容器秒级启动，自带官方 **Redpanda Console（`:8085`）** 浏览器可视化面板，让抽象的消息流动变得肉眼可见。

现在，请忘掉 JS 里 `queue.shift()` 那种“读走一条、队列里就少一条”的传统队列直觉！

**请用“银行顺序流水账本 + 每位查账员自己的书签”来理解 Kafka / Redpanda 的底层存储模型：**

```mermaid
flowchart LR
    P["Producer 生产者<br/>(例如 Order API)"] -- "永远只往末尾追加写<br/>Append-Only" --> Topic

    subgraph Topic["Topic 主题：lab01.orders（逻辑分类，如'订单事件频道'）"]
        direction TB
        subgraph P0["Partition 0（物理日志分片 #0）"]
            direction LR
            M00["Offset 0<br/>ord-101"] --> M01["Offset 1<br/>ord-104"] --> M02["Offset 2<br/>ord-107"] --> M03["Offset 3<br/>ord-110"]
        end
        subgraph P1["Partition 1（物理日志分片 #1）"]
            direction LR
            M10["Offset 0<br/>ord-102"] --> M11["Offset 1<br/>ord-105"] --> M12["Offset 2<br/>ord-108"]
        end
        subgraph P2["Partition 2（物理日志分片 #2）"]
            direction LR
            M20["Offset 0<br/>ord-103"] --> M21["Offset 1<br/>ord-106"] --> M22["Offset 2<br/>ord-109"]
        end
    end

    C_A["Consumer Group A（履约服务）<br/>P0 书签=3 | P1 书签=2 | P2 书签=2"] -. "按各自书签拉取<br/>读完不会删消息!" .-> Topic
    C_B["Consumer Group B（短信服务）<br/>P0 书签=1 | P1 书签=0 | P2 书签=1"] -. "独立书签 互不干扰" .-> Topic
```

我们把图里的 **7 个核心术语**按“从大到小、先问题再名词”一次讲透：

1. **Broker（消息代理节点 / 邮局大楼）**
   - 就是运行着 Redpanda / Kafka 服务的那台服务器实例（在我们本机 Docker 里就是 `gx-redpanda` 这 1 个容器；生产环境通常会部署 3 台以上 Broker 组成集群，互做副本容灾，挂一台不丢数据）。
2. **Producer（生产者 / 寄件人）**
   - 负责往 Broker 里发送消息的客户端程序（比如我们的 `Order API`）。
3. **Topic（主题 / 业务频道）**
   - 消息的**逻辑分类名**，类似数据库里的“表名”或微信公众号里的不同频道。比如订单创建发往 `order.created`，支付成功发往 `payment.succeeded`，彼此隔离互不串台。
4. **Partition（分区 / 同一主题下的并行队列分片）**
   - **为什么要把一个 Topic 拆成多个 Partition（比如 3 个、6 个、12 个）？**
     - 如果所有订单全写进**同一个文件**，单台机器的磁盘吞吐和单消费者速度很快就到天花板了！
     - 把一个 Topic 拆成多个物理有序的 **Partition（分区）**后：
       1. 生产者可以并发往多个分区同时写，**横向扩展吞吐量**；
       2. 下游可以开多个消费者实例同时分别消费不同分区，**横向扩展消费速度**；
       3. 在多节点集群里，不同分区还能分散存储在多台物理机磁盘上！
   - **物理真相**：每个 Partition 在底层磁盘上就是一个**只能向末尾追加写的日志文件（Append-Only Log）**。因为是顺序追加写磁盘（而非随机寻道修改），机械盘都能跑出几百 MB/s，SSD 更是轻松破 GB/s——这就是 Kafka / Redpanda 吞吐量碾压传统关系型数据库的底层秘密！
5. **Offset（偏移量 / 账本里的递增行号）**
   - 在**同一个 Partition 内**，每追加写入一条消息，Broker 都会给它分配一个从 `0` 开始严格单调递增的 64 位整数编号：`0, 1, 2, 3, ...`，这就是 **Offset**。
   - **核心铁律**：
     - Offset **只在单个 Partition 内部唯一且递增**（`Partition 0` 有 Offset `0`，`Partition 1` 也有 Offset `0`，两者互相独立）。
     - 消费者读完 Offset `2` 后，消息**并不会从磁盘删除**！消息会根据**数据保留策略（Retention Policy，例如默认保留 7 天或最大 10GB）**由后台统一清理过期日志段。
     - 消费者只需要告诉 Broker：“我读到 Offset `2` 并处理完了，帮我把书签挪到 `3`（下一条待读位置）”，这个动作就叫做 **提交偏移量（Commit Offset）**。
6. **Consumer（消费者 / 读账本的工人）与 Consumer Group（消费者组 / 协作团队）**
   - 一个正在运行并拉取消息的 Go 进程就是一个 **Consumer**。
   - 多个功能完全相同、为了共同分担消费压力而水平扩容出来的 Consumer 实例，配置了同一个 `GroupID`（例如 `order-fulfillment-group`），它们就组成了一个 **Consumer Group（消费者组）**。
   - **书签（Committed Offset）是按 `Consumer Group` 维度保存的**（存在内部系统 Topic `__consumer_offsets` 中）。
7. **Consumer Lag（消费堆积 / 消费延迟）**
   - 定义非常直白：
     $$\text{Lag} = \text{该分区最新写入的末尾位置 (High Watermark / LEO)} - \text{该消费者组已提交的 Offset}$$
     *(注：**High Watermark（高水位）**指副本已确认安全可读的最新末尾位置，**LEO（Log End Offset，日志末尾偏移量）**指下一条即将写入消息的编号；单节点本机环境下两者数值相等。)*
   - **举个例子**：`Partition 0` 里已经写到了第 `1000` 条（下一个可写位置为 `1000`），但你的订单消费组只提交到了 `920`，那当前 `Lag = 80`，意味着还有 **80 条消息积压在队列里等着被消费**。
   - **线上排障黄金指标**：如果监控大屏上 `Lag` 在高峰期短暂上涨后很快降回 `0`，说明削峰填谷非常健康；如果 `Lag` 持续单边飙升下不来，说明**消费者处理速度跟不上生产速度（或消费者卡死了）**，必须立刻报警排查！

---

### 3.3 必考难点：Partition 与 Consumer Group 的三种拓扑及并发上限铁律

几乎所有 MQ 初学者都会在这里绕晕。请把下面这条** Kafka / Redpanda 宇宙第一分配铁律**刻进脑子里：

> **铁律**：在**同一个 Consumer Group 内部**，任意一个 **Partition 在同一时刻最多只能被组内的 1 个 Consumer 实例消费**！（但 1 个 Consumer 实例可以同时负责多个 Partition。）

为什么这么规定？因为如果同一个组里的 2 个消费者同时去拉同一个 Partition 的数据，就会互相抢消息、乱序、且根本无法用一个递增的 `Committed Offset` 来记录消费进度！

根据这条铁律，立刻推导出三种你必须一眼看穿的真实拓扑：

```mermaid
flowchart TD
    subgraph Case1["场景 A：负载均衡甜点区（3 分区 = 3 消费者）"]
        direction LR
        A_P0["P0"] --> A_C1["Group-Order: Worker-1"]
        A_P1["P1"] --> A_C2["Group-Order: Worker-2"]
        A_P2["P2"] --> A_C3["Group-Order: Worker-3"]
    end

    subgraph Case2["场景 B：过度扩容浪费！（3 分区 < 4 消费者）"]
        direction LR
        B_P0["P0"] --> B_C1["Group-Order: Worker-1"]
        B_P1["P1"] --> B_C2["Group-Order: Worker-2"]
        B_P2["P2"] --> B_C3["Group-Order: Worker-3"]
        B_IDLE["Group-Order: Worker-4<br/>⚠️ 0 个分区！彻底空转闲置"]
    end

    subgraph Case3["场景 C：一对多发布/订阅广播（2 个不同 Group）"]
        direction LR
        C_P0["P0"] --> G1_C1["Group-Fulfill: Worker-1<br/>(写订单落库)"]
        C_P1["P1"] --> G1_C2["Group-Fulfill: Worker-2<br/>(写订单落库)"]
        C_P0 -. "同一份消息独立再读一份!" .-> G2_C1["Group-SMS: Worker-1<br/>(发短信通知)"]
        C_P1 -. "同一份消息独立再读一份!" .-> G2_C1
    end
```

看懂这三张图，你就彻底打通了 MQ 拓扑的任督二脉：

1. **组内竞争（点对点负载均衡）**：同属 `Group-Order` 的多个消费者，会自动瓜分 Topic 的所有分区。一条订单消息在 `Group-Order` 里只会被其中 1 个 Worker 消费，实现水平扩容提速。
2. **并发上限铁律（面试高频！）**：如果一个 Topic 只有 `3` 个 Partition，就算你把消费者微服务扩容到 `10` 台机器（10 个同组实例），也只有 `3` 台在干活，**另外 `7` 台永远闲着发呆**！因此：**同一个 Consumer Group 的最大有效实例并发数 = Topic 的 Partition 数量**。
3. **组间广播（发布 / 订阅 Pub-Sub）**：想要让“下单成功”这一条消息既触发订单履约、又触发发短信、又触发数据仓库统计？完全不用把消息发三遍！让三个下游服务各自配置**不同的 `GroupID`**（`group-fulfill`、`group-sms`、`group-bi`），每个组维护自己独立的 Offset 书签，互不影响、各自读取完整消息流！

---

### 3.4 什么是 Rebalance（重平衡）？杀掉一个消费者后会发生什么？

假设刚才的**场景 A** 中，3 个 Partition 正由 `Worker-1 (P0)`、`Worker-2 (P1)`、`Worker-3 (P2)` 稳定消费。突然之间，`Worker-2` 所在服务器宕机或发版重启了！

此时如果不做任何处理，`Partition 1` 的消息就会彻底无人消费、`Lag` 无限堆积。为了自动容错，Kafka / Redpanda 协议内置了一套自动交接机制——**重平衡（Rebalance）**：

```mermaid
sequenceDiagram
    participant W1 as Worker-1 (负责 P0)
    participant W2 as Worker-2 (负责 P1)
    participant Coord as Group Coordinator<br/>(Broker 内部协调器)
    participant W3 as Worker-3 (负责 P2)

    Note over W1,W3: 正常运行期：各 Worker 定期发送心跳 (Heartbeat) 证明自己活着
    W2--xCoord: 💥 Worker-2 进程被 Kill / 网络断连，心跳超时 (Session Timeout)
    Coord->>W1: 触发 Rebalance：通知重新加入组 (JoinGroup)
    Coord->>W3: 触发 Rebalance：通知重新加入组 (JoinGroup)
    Note over W1,W3: 短暂交接窗口：暂停拉取被回收的分区，提交已处理完的 Offset
    Coord-->>W1: 下发新分配方案：Worker-1 负责 [P0, P1]
    Coord-->>W3: 下发新分配方案：Worker-3 负责 [P2]
    Note over W1,W3: 恢复消费！Worker-1 从 P1 上次提交的 Offset 无缝接管继续干活 ✅
```

**什么时候会触发 Rebalance？** 记住这 4 种典型场景：
1. 组内有**新消费者加入**（例如你上线扩容启动了 `Worker-3`）；
2. 组内有**消费者主动优雅退出**（收到 `Ctrl+C` / `SIGTERM` 发送 `LeaveGroup` 请求，协调器毫秒级立刻触发交接，几乎无等待）；
3. 组内有**消费者意外崩溃或假死超时**（超过 `SessionTimeout`，默认约 45 秒没发心跳；或者某条消息处理卡了太久超过了 `MaxPollInterval`，协调器误以为它死掉了将其踢出组！）；
4. 订阅的 Topic **Partition 数量发生扩增**。

> **架构师进阶细节（Cooperative Sticky Rebalance）**：
> 早期 Kafka 使用“一刀切”停服式 Rebalance（Eager Rebalance）：哪怕只是加了一台机器，全组所有消费者也必须**全部停下手里所有分区**重新洗牌（Stop-The-World 全局停顿抖动）。  
> 现代客户端（包括我们使用的 **`twmb/franz-go` 默认启用的 `CooperativeStickyBalancer`**）采用**协作粘性增量重平衡**：只精准剥离需要迁移的那一小部分分区（例如把 `P1` 挪给新节点），**其他不受影响的分区全程零停顿继续消费**！

---

### 3.5 一条消息（Record）长什么样？生产者如何决定路由到哪个 Partition？

在打开 Redpanda Console 肉眼看消息之前，先拆解一条 Kafka / Redpanda **消息记录（Record）**的内部结构——其实和你熟悉的 **HTTP 请求**非常像：

| 字段 | 谁生成？ | 类比 HTTP | 核心作用 |
| :--- | :--- | :--- | :--- |
| **`Key`（字节数组，可选）** | Producer 写入 | URL 路由参数 | 决定消息哈希路由到哪个 Partition（保局部顺序的核心！） |
| **`Value`（字节数组）** | Producer 写入 | HTTP Body | 真正的业务载荷（通常为 JSON 或 Protobuf 序列化字节） |
| **`Headers`（键值对列表，可选）** | Producer 写入 | HTTP Headers | 存放元信息（如 `trace_id`、`event-type`、DLQ 失败原因），无需解析 `Value` 即可读取 |
| **`Timestamp`（时间戳）** | Producer/Broker | `Date` 请求头 | 记录消息产生/落盘时间，可用于按时间点回溯重放 |
| **`Partition` & `Offset`** | **Broker 写入时自动分配** | 流水号 | 唯一确定这条消息在 Topic 中的物理坐标 |

当你用 Go 往有 3 个分区的 `lab01.orders` 发送这条 Record 时，它具体落进 `P0`、`P1` 还是 `P2`？取决于你有没有传 **Message Key（消息键）**：

| 情况 | 路由策略 | 效果与适用场景 |
| :--- | :--- | :--- |
| **指定了 `Key`（例如 `Key = "ORD-1001"`）** | 对 `Key` 做一致性哈希：`hash(Key) % PartitionCount` | **所有相同 `Key` 的消息 100% 落入同一个 Partition**！确保同一笔订单的 `创建 → 支付 → 取消` 严格按发送顺序排列（`01b` 会深度剖析局部有序性）。 |
| **未指定 `Key`（`Key == nil`）** | 粘性轮询（Sticky Partitioner）：按批次均匀轮流打散到各个分区 | **吞吐最大化、负载最均匀**，适合彼此毫无顺序依赖的独立通知/日志事件。 |

> **注意数据倾斜（Hot Partition）**：如果你给所有消息都乱填同一个固定 Key（比如都写 `Key = "order"`），哈希结果永远落到同一个分区，其余分区彻底闲置，并发退化成单线程！Key 的选择必须具备**高基数（High Cardinality，即取值种类非常多且分散，如成千上万个不同的 `order_id`、`user_id`）**。

---

## 4. 高发踩坑与反模式（零基础认知红黑榜）

### 坑 1：把 Partition 数量当成“随便设成 1，以后不够再说”或“一口气设成 1000”
- **❌ 错误做法**：建 Topic 时偷懒用默认 `1` 个分区（导致消费端怎么扩容都只能 1 个实例干活），或者听信“分区越多越快”一口气给一个小业务建 `500` 个分区（导致 Broker 文件句柄暴涨、内存吃紧、Rebalance 极慢）。
- **✅ 正确做法**：
  - 记住：**Kafka/Redpanda 的 Partition 数量只能增加，不能减少**！而且一旦增加分区数，同一个 `Key` 的 `hash(Key) % N` 取模结果会改变，**扩容瞬间会短暂破坏同 Key 路由一致性**。
  - 中小业务一般按**未来 1~2 年峰值消费者实例数的 2 倍**提前规划为质数或偶数（如 `3`、`6`、`12`，本课程实验统一用 **`3` 个分区**，方便本地开 1~3 个终端肉眼观察分配）。

### 坑 2：误把“重起一个新的 Group 消费”当成“给原有服务扩容”
- **❌ 错误做法**：想给订单消费服务提速，启动第二个实例时顺手把 `GroupID` 写成了 `order-group-2`（和第一个实例 `order-group-1` 不一样）。结果不仅没分担压力，反而让**每条订单被两个实例各消费了一遍，触发双倍扣款/发货事故**！
- **✅ 正确做法**：
  - **扩容分担压力（负载均衡）** → 所有副本必须用**完全相同的 `GroupID`**；
  - **独立新业务订阅同一事件流（广播）** → 必须用**不同的 `GroupID`**。

### 坑 3：宿主机 Go 程序连接 Docker Redpanda 时填错端口 `9092` 或 `redpanda:9092`
- **❌ 错误做法**：网上随便抄一段 Kafka 配置写 `localhost:9092` 或 `redpanda:9092`，在 Windows 本机运行 Go 程序直接报 `connection refused` 或 `lookup redpanda: no such host`。
- **✅ 正确做法**：牢记 [`infra/README.md`](../../infra/README.md) 中的双监听地址约定：
  - **Windows 宿主机运行的 Go 程序** → 连接 **`localhost:19092`**（external 监听器）；
  - **Docker `gx-net` 内部容器（如 Console）** → 连接 **`redpanda:9092`**（internal 监听器）。

### 坑 4：消费了一条消息后找不到它了，以为被“删了”，或者反过来以为 `Consumer` 一连上默认就能读到历史所有消息
- **❌ 错误做法**：先往 Topic 发了 10 条消息，然后才第一次启动一个全新的 Consumer Group（默认 `ResetOffset` 为 `Latest / AtEnd`），结果程序启动后一条消息都没打印，误以为消息丢失或程序坏了！
- **✅ 正确做法**：彻底理解 **新消费组的初始位点策略（Initial Offset Reset）**：
  - **`AtStart`（即 Kafka 的 `earliest`）**：如果这个 `GroupID` 从未提交过 Offset，就从分区最开头（Offset `0`）把历史积压消息全部补消费一遍；
  - **`AtEnd`（即 Kafka 的 `latest`，很多客户端默认值！）**：如果这个 `GroupID` 从未提交过 Offset，**忽略启动前就已经存在的历史消息**，只从“启动这一刻之后新来的消息”开始消费！
  - 注意：该配置**只在全新 Group 尚无已提交 Offset 时生效**；一旦提交过 Offset，重启后永远严格从上次提交的 Offset 继续读。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：什么时候该上 Kafka/Redpanda，什么时候千万别上？

| 业务场景 | 推荐方案 | 为什么？（Trade-off 权衡） |
| :--- | :--- | :--- |
| **用户查询商品详情 / 实时登录鉴权** | **同步 HTTP / gRPC**（不要用 MQ！） | 前端必须立刻拿到精确结果才能渲染页面；引入 MQ 反而把简单同步查询变复杂，还引入了最终一致性的交互复杂度。 |
| **高并发秒杀下单削峰、订单状态广播给多下游、日志/计费事件流** | **Redpanda / Kafka（事件流引擎）** | 吞吐极高、顺序落盘不丢数据、天然支持多 Consumer Group 独立订阅与历史回溯重放。 |
| **只需要“定时延迟 30 分钟关单”或“单个后台发邮件/切文档小任务”** | **轻量任务队列（如 Redis + `asynq`，Stage 4 精讲）** | Kafka/Redpanda **原生不支持任意秒级的单条消息精准延迟投递**，也不适合按单条任务 ID 查执行状态/取消任务；这类作业队列需求用 Redis 任务队列更顺手（Stage 4 会写专门 ADR 深度对比）。 |
| **同一个 Go 进程内控制 20 个并发爬虫协程** | **Go `channel` + Worker Pool** | 进程内纯内存纳秒级通信，不需要跨机器持久化，别拿大炮打蚊子。 |

### 5.2 AI 生成 MQ 架构与配置审查哨兵

> 如果你让 AI 帮你设计本机或生产环境的 Kafka / Redpanda 方案，审代码与配置时**必须盯紧这 3 处高频隐患**：
> 1. **忽略双监听地址（`advertised.listeners`）**：AI 生成的 Kafka/Redpanda Docker Compose 经常只暴露一个 `9092`，导致宿主机 Go 客户端握手后拿到容器内 hostname 而连接失败（排查关键词：`advertise-kafka-addr`、`19092`）。
> 2. **默认依赖 `auto.create.topics.enable` 隐式建 Topic**：AI 写 Demo 时经常不显式创建 Topic，让 Broker 自动建出只有 **`1` 个分区、1 个副本**的默认 Topic——上线后消费者死活扩不了并发！（排查关键词：显式建 Topic + 确认 Partition 数与 Replication Factor）。
> 3. **未设置合理的保留策略（Retention）导致磁盘打满崩溃**：生产环境如果把消息保留时间配成无限或过大而没配磁盘上限（`retention.bytes`），突发大流量日志会把 Broker 磁盘写满导致整个集群不可写！

---

## 6. 动手实验（零代码初体验：用 `rpk` + Redpanda Console 肉眼看透 MQ！）

> 在写一行 Go 代码之前，我们先用 **10 分钟**把本机 Redpanda 跑起来，通过浏览器 **[http://localhost:8085](http://localhost:8085)** 亲眼看到 Topic、Partition、Offset、Key 路由和 Consumer Group Lag 是怎么工作的！

### 步骤 1：启动本机 `mq` 基础设施（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile mq up -d
docker compose --profile mq ps
```

确认 `gx-redpanda` 状态为 `(healthy)`，`gx-redpanda-console` 为 `Up`。

### 步骤 2：创建一个 3 分区的 Topic 并发送带 Key / 不带 Key 的消息

在 PowerShell 中逐条执行（`rpk` 是 Redpanda 内置的瑞士军刀命令行工具）：

```powershell
# 1. 显式创建 3 个分区的测试主题 demo.hello-mq
docker exec -it gx-redpanda rpk topic create demo.hello-mq -p 3

# 2. 查看 Topic 分区详情
docker exec -it gx-redpanda rpk topic describe demo.hello-mq

# 3. 发送 4 条带有 Key 的消息（使用 -f "%k:%v\n" 指定冒号前为 Key，冒号后为 Value；
#    用 "`n" 拼接避免 Windows PowerShell 管道默认附带 \r 回车符）
([string]::Join("`n", @(
  "ORD-1001:step1-created"
  "ORD-1001:step2-paid"
  "ORD-1002:step1-created"
  "ORD-1003:step1-created"
))) | docker exec -i gx-redpanda rpk topic produce demo.hello-mq -f "%k:%v\n"
```

**预期终端输出**（注意观察哪两条消息落进了**完全相同的 Partition**！）：
```text
Produced to partition 1 at offset 0 with timestamp ...
Produced to partition 1 at offset 1 with timestamp ...
Produced to partition 0 at offset 0 with timestamp ...
Produced to partition 2 at offset 0 with timestamp ...
```
看！两条 Key 都是 `ORD-1001` 的消息，**精准地落进了同一个 Partition**，且 Offset 严格递增（`0 → 1`）！

### 步骤 3：打开 Redpanda Console 肉眼验证（最震撼的一步）

1. 打开浏览器访问 **[http://localhost:8085](http://localhost:8085)**；
2. 点击左侧导航栏 **Topics → `demo.hello-mq`**：
   - 在 **Messages** 页签中，你能清楚看到每一条消息的 **Partition 编号、Offset 编号、Timestamp、Key、Value**；
   - 在 **Partitions** 页签中，能看到 `Partition 0 / 1 / 2` 各自的 `Low Watermark`（最早可读 Offset）与 `High Watermark`（最新写入末尾 Offset）。
3. 现在用命令行模拟一个 Consumer Group 读取 2 条消息并提交 Offset：
   ```powershell
   docker exec -it gx-redpanda rpk topic consume demo.hello-mq --group demo-view-group -n 2
   ```
4. 回到浏览器刷新，点击左侧 **Consumer Groups → `demo-view-group`**：
   - 你会亲眼看到每个分区的 **`Committed Offset`（已读进度）** 和 **`Lag`（还剩几条未读堆积）**！
   - 再次点击 **Topics → `demo.hello-mq` → Messages**，验证一下：**刚刚被消费掉的那 2 条消息还静静躺在账本里，丝毫没有被删除！**

### 步骤 4：清理本节小实验 Topic（可选）

```powershell
docker exec -it gx-redpanda rpk topic delete demo.hello-mq
```

---

## 7. 思考题与自测（Check Your Understanding）

1. **容量与扩容题**：你的电商系统有一个 `order.created` Topic，初始创建时设置了 **4 个 Partition**。大促期间消费 Lag 飙升到 10 万条，运维同事一口气把订单消费者服务从 4 个副本扩容到了 **8 个副本**（全部使用同一个 `GroupID`）。请问消费速度会翻倍吗？应该如何正确解决？
2. **多业务协作题**：现在 `order.created` 已经有一个 `order-fulfill-group` 在负责把订单落库。产品经理提出新需求：“每次有新订单，还要同步给用户加积分，而且哪怕积分服务今晚停机维护 2 小时，明天恢复后也要把昨晚漏掉的积分全部补发上。”请问应该怎么利用 Redpanda 的机制设计，需要改订单服务代码吗？
3. **书签与重放题**：如果 `order-fulfill-group` 的消费代码出了一个 Bug，把最近 1 小时收到的消息金额都算错了。Bug 修复上线后，不让生产者重新发消息，有没有办法让 `order-fulfill-group` 重新消费这 1 小时的历史消息？背后依赖的是 Kafka/Redpanda 的哪两个底层特性？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **容量与扩容参考思路**：
   - **完全不会翻倍！** 根据同组分配铁律（一个 Partition 同一时刻最多只能被组内 1 个 Consumer 消费），4 个 Partition 最多只能驱动 4 个活跃消费者实例，多扩容出来的 4 个实例将处于 0 分区闲置状态。
   - **正确解法（按优先级）**：
     1. 先排查单消费者为什么慢（是不是一条条查 DB/写 DB 没做批量？是不是下游 RPC 超时？）；
     2. 在单消费者内部按消息 Key 做哈希分片协程池并发（保证同 Key 顺序的前提下提升单实例吞吐，注意 Offset 提交边界）；
     3. 若确定需要更多进程级并发，调大 Topic 的 Partition 数量（例如从 4 扩到 8，需评估扩容瞬间对同 Key 顺序的短暂影响），再对应扩容消费者副本数。
2. **多业务协作参考思路**：
   - **订单服务一行代码都不用改！** 只需要让积分服务作为一个全新的 Consumer Group（例如 `GroupID = "order-points-group"`）去订阅同一个 `order.created` Topic。
   - 积分服务今晚停机 2 小时期间，它的 `Committed Offset` 会停在停机前的最后一条（`Lag` 增长，但消息安稳保存在 Redpanda 磁盘日志中，丝毫不影响 `order-fulfill-group` 正常履约）。明天积分服务重启后，会自动从上次提交的 Offset 断点续传，把昨晚积压的积分一条不漏全部补发完毕。
3. **书签与重放参考思路**：
   - **完全可以！** 只需要暂停该 Consumer Group，使用运维工具（如 `rpk group seek` 或 Redpanda Console 的 **Reset Offsets** 功能）把 `order-fulfill-group` 的 `Committed Offset` 回拨到 1 小时前的时间戳对应位点，再重启消费者即可重放消费！
   - 背后依赖的两大底层特性：① **追加日志持久化保留策略（读完不删消息）**；② **消费进度（Offset）由消费组独立维护、支持按时间戳或位点重置**。同时注意：为了保证重放不会导致“重复扣款/重复发券”，消费者必须具备下一篇 `01b` 要讲的**幂等性（Idempotency）**！

</details>

---

> **下一篇衔接**：现在你已经用肉眼看清了消息在 Redpanda 里是怎么存、怎么分片、怎么被消费组接管的。但在真实生产环境里，**“网络会超时、进程会在提交 Offset 前一毫秒崩溃、消息会重复送达、还会混进格式损坏的毒丸消息卡死整个分区”**！  
> 立刻进入下一篇 **[01b — MQ 工程可靠性、消费者幂等性、死信队列与 `twmb/franz-go` 生产实战](./01b-mq-reliability-idempotency-and-franz-go.md)**，亲手把这套理论写成生产级 Go 代码，并在 `lab01` 中亲手“杀节点、造重复、投毒丸”逐一击破！
