# 01b — MQ 工程可靠性、消费者幂等性、死信队列与 `twmb/franz-go` 生产实战

> **所属阶段**：Stage 3A（上）— 消息队列生产级可靠性工程与 Go 实战  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [01a — 消息队列零基础完全精讲：核心价值、Kafka/Redpanda 架构模型与 Console 可视化实战](./01a-mq-concepts-and-redpanda-architecture.md)
> - [03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md)
> - [08 — `context.Context` 树形取消与防泄漏](../01-go-internals/08-context-propagation-and-lifecycle.md)  
> **下一篇**：[02 — 分布式一致性、Redis + Lua 原子预扣、分布式锁与 Transactional Outbox](./02-distributed-consistency-and-locks.md)  
> **配套实验**：[Mini-Lab 1 — Redpanda 从零到一：分区路由、Rebalance、幂等去重与 DLQ 实战](./labs/lab01-redpanda-zero-to-one/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从 Producer、Broker、Consumer 三端完整讲清**消息为什么会丢、为什么会重复**，并用双时序图推导 `At-most-once` 与 `At-least-once` 的根本分水岭。
- [ ] 彻底建立**“网络分布式系统中重复消费是常态，业务最终必须靠消费者幂等兜底”**的架构师心智，能够对比并落地数据库唯一去重表、状态机条件更新与 Redis 去重三种幂等方案。
- [ ] 能够清晰划定**局部顺序消费**的适用边界（同 Key 同 Partition），并设计生产级**失败分级重试 + 死信队列（DLQ）**机制，彻底杜绝单条“毒丸消息”卡死整个分区的线上事故。
- [ ] 能够独立写出生产级 **`twmb/franz-go`** 生产者与手动提交消费者代码（含 `DisableAutoCommit`、`BlockRebalanceOnPoll`、`OnPartitionsRevoked` 钩子与 OS 信号优雅退出），并能审出 AI 生成 Kafka/Go 代码中的 4 大致命陷阱。

---

## 2. TS / Python 心智对照（为什么“发了消息就只会被执行一次”是最大错觉？）

> **一句话建立直觉**：做前端时，你一定处理过“用户手抖连点两次支付按钮，或者 `fetch` 请求超时了你不知道后端到底扣款成功没”——那时候你学过**防抖（Debounce）和接口 `X-Idempotency-Key`（幂等键）**。  
> 在分布式消息队列里，**网络抖动、消费者处理到一半被 Kubernetes 重启、Rebalance 交接**每天都在发生！因此，你永远不能假设“我往 MQ 里发了一条消息，下游就保证恰好只收到一次”。

| 工程问题 | 前端 / HTTP API 常见直觉 | 消息队列（Redpanda / Kafka）生产现实 |
| :--- | :--- | :--- |
| **调用超时后怎么办？** | 弹出提示让用户重试，或 Axios 拦截器自动重试 | Producer 收不到 Broker 的 ACK 确认会自动重试；Consumer 处理完但来不及 Commit Offset 就挂了，重平衡后会被**再投递一遍** |
| **消息格式坏了怎么办？** | HTTP 直接返回 `400 Bad Request` 结束本次请求 | MQ 消费者**没有前端可返回 400**！如果你一直报错又不提交 Offset，消费者会死循环反复重试同一条坏消息，把后面 10 万条正常订单全部堵死！ |
| **执行顺序有保证吗？** | `await step1(); await step2();` 天然严格顺序 | **多 Partition 之间毫无顺序保证**！只有发往同一个 Partition 且单线程/同 Key 串行消费的消息，才严格有序 |
| **客户端库选择** | JS 用 `kafkajs`；Python 用 `confluent-kafka` / `aiokafka` | Go 工业界现代首选 **`twmb/franz-go`**（纯 Go 零 CGO 编译噩梦、原生支持 Windows、协议覆盖最全、性能顶级） |

---

## 3. 核心原理深度剖析

### 3.1 消息全链路防丢三道防线（一条消息的一生）

初学者常问：“用了消息队列，消息还会丢吗？”  
答案是：**只要配置不对，Producer、Broker、Consumer 三个环节每一个都能把消息弄丢！**

```mermaid
flowchart LR
    P["① Producer 端<br/>发消息给 Broker"] -- "RequiredAcks = AllISRAcks<br/>+ 开启幂等写防止网络重试写重" --> B["② Broker 端<br/>主副本写盘 + 同步从副本"]
    B -- "关闭 AutoCommit<br/>先处理完业务再手动 Commit" --> C["③ Consumer 端<br/>拉取、业务落库、提交 Offset"]

    style P fill:#e8f0fe,stroke:#1967d2
    style B fill:#fef7e0,stroke:#f9ab00
    style C fill:#e6f4ea,stroke:#1e8e3e
```

逐一守住这三道防线：

1. **第一关：Producer 端（确认机制 `acks`）**
   - 当 Go 代码调用发送方法时，Producer 必须告诉 Broker：“你什么时候才能回复我‘发送成功’（**ACK，Acknowledgement 确认回执**）？”
   - 有三种级别：
     - **`acks = 0`（发完不管）**：Go 把数据包扔进网卡缓冲区就算成功，Broker 挂了都不知道——**吞吐最高，但随时丢消息**（只适合极不重要的埋点日志）。
     - **`acks = 1`（主副本确认）**：只有该分区的**主副本（Leader）**写入后就返回成功。如果 Leader 刚回复完成功、还没同步给备份机器就断电宕机，这条消息依然永久丢失！
     - **`acks = all / -1`（全同步副本确认，`franz-go` 中为 `kgo.AllISRAcks()`，生产默认推荐！）**：必须等 Leader 和所有处于同步列表（**ISR，In-Sync Replicas，与主副本保持数据同步的副本集合**）里的备份节点都写成功才返回 ACK。
   - **顺带开启幂等生产者（Idempotent Producer）**：网络超时导致 Producer 重试发同一条消息时，Broker 会根据 `ProducerID + SequenceNumber` 自动识别并丢弃重复写入，**`twmb/franz-go` 在默认 `AllISRAcks` 下会自动开启此特性**（零心智负担）。
2. **第二关：Broker 端（多副本冗余，生产集群常识）**
   - 本机学习因为只有 1 个 `gx-redpanda` 容器，副本因子（Replication Factor）是 `1`。
   - **生产环境铁律**：至少 3 台 Broker，重要业务 Topic 设置 `replication-factor = 3` 且 `min.insync.replicas = 2`（至少 2 个副本落盘成功才算写成功），这样任意坏掉 1 台物理机都不丢单且服务不中断。
3. **第三关：Consumer 端（生死线：何时提交 Offset？）**
   - 这是初学者**90% 线上丢单或重复扣款事故的真正根源**！我们下一节用双时序图彻底解剖。

---

### 3.2 投递语义大揭秘：为什么工业界几乎 100% 选择 `At-least-once + 幂等`？

在分布式消息系统里，有三个听起来很唬人的专业术语——**消息投递语义（Delivery Semantics）**：
- **至多一次（At-most-once）**：消息可能丢，但绝不重复；
- **至少一次（At-least-once）**：消息绝不丢，但可能重复；
- **精确一次（Exactly-once）**：消息既不丢、也不重复。

为什么会出现“丢”或“重”？核心完全取决于**消费者代码里，“写数据库（执行业务）”和“提交 Offset（挪动书签）”这两行代码的先后顺序**！

请盯紧下面这张**双路径宕机推演时序图**：

```mermaid
sequenceDiagram
    participant RP as Redpanda Broker
    participant C as Consumer 进程
    participant DB as PostgreSQL 业务库

    Note over RP,DB: ❌ 路径 A：自动提交 / 先 Commit Offset 再执行业务（At-most-once：会丢单！）
    RP-->>C: 1. 拉取到消息 Offset=42 (订单 ORD-999)
    C->>RP: 2. 立刻提交 Offset=43（书签已挪走！）
    C->>DB: 3. 正准备写数据库... 💥 进程突然 OOM / 断电崩溃！
    Note over RP,DB: 重启后从 Offset=43 继续读，Offset=42 订单永久蒸发！（严重丢单！）

    Note over RP,DB: ✅ 路径 B：关闭自动提交，先执行业务成功再手动 Commit（At-least-once：不丢单！）
    RP-->>C: 1. 拉取到消息 Offset=42 (订单 ORD-999)
    C->>DB: 2. 执行业务并成功 COMMIT 落库 ✅
    C--xRP: 3. 正准备提交 Offset=43... 💥 进程崩溃或网络断连！
    Note over RP,DB: 触发 Rebalance，新消费者从 Offset=42 重新拉取并再次收到 ORD-999！（重复投递！）
```

看懂上面两段流程，你就瞬间彻悟了整个分布式消息工程的基石结论：

1. **千万不要相信客户端默认的“自动定期提交（Auto Commit）”！**  
   绝大多数 Kafka 客户端默认每隔 5 秒在后台自动提交你**拉取（Poll）到内存里**的 Offset，根本不管你内存里的这批消息写数据库成功了没有！一旦拉取后 5 秒内进程崩了或处理报错，消息就悄悄丢失了。**生产环境必须显式 `kgo.DisableAutoCommit()`，严格改为先处理业务、成功后手动提交 Offset！**
2. **为什么不能迷信 Kafka 原生“全链路 Exactly-once”？**  
   Kafka 确实提供了一套内部事务 API（`Consume → Transform → Produce`），但那**只对“从 Kafka 读、再写回 Kafka”有效**！只要你的消费者需要调用外部 PostgreSQL、发短信、调支付宝接口，Kafka 无法和外部数据库构成一个免费的跨系统原子事务——在“DB 提交成功”与“向 Broker 提交 Offset”之间，永远存在那 1 毫秒的崩溃时间窗！
3. **工业界唯一真理（黄金公式）**：
   $$\text{业务级精确一次 (Effectively-once)} = \text{关闭自动提交 (At-least-once)} + \text{消费者业务幂等 (Idempotency)}$$
   也就是：**承认并拥抱“消息一定会偶发重复投递”，但在消费端用幂等设计保证“同一条消息哪怕执行 1 次、2 次还是 10 次，对数据库和用户余额的最终结果完全一模一样”！**

---

### 3.3 局部顺序性（Ordering）与并发消费的隐藏杀手

假设一笔订单 `ORD-1001` 会依次产生 3 条事件：
`① CREATED（已创建）` → `② PAID（已支付）` → `③ SHIPPED（已发货）`

如果这 3 条消息因为没设 Key 被随机打散到了 `Partition 0 / 1 / 2`，由 3 个消费者并发处理，很可能 `③ SHIPPED` 比 `① CREATED` 早 5 毫秒到达数据库——结果履约服务一看“查无此订单”，直接报错！

**保证业务顺序的两条铁律（缺一不可！）**：
1. **生产端必须用业务核心实体 ID 作为 Key**：将 `Record.Key = []byte(event.OrderID)`。因为 `hash("ORD-1001") % 3` 永远算出同一个分区号，这 3 条事件会按发送先后顺序严格排在同一个 Partition 的连续 Offset 里（比如 Offset `10, 11, 12`）。
2. **消费端对同一个 Partition 内部必须顺序处理（或按 Key 哈希路由到固定子协程串行处理）**！

> **新手致命反模式警示**：很多刚学完 Go 并发的同学写消费者时，拉到一批消息后直接写：
> ```go
> // ❌ 致命反模式！彻底破坏顺序 + 导致丢消息！
> fetches.EachRecord(func(r *kgo.Record) {
>     go processOrder(r) // 盲目异步扔进 Goroutine！
> })
> client.CommitUncommittedOffsets(ctx) // 后台协程还没执行完就提交了 Offset！
> ```
> 这段短短 4 行代码同时犯了 **3 个 P0 级事故**：
> 1. **顺序崩塌**：同一个 Partition 的 Offset `10 (CREATED)` 和 `11 (PAID)` 被扔进两个并发 Goroutine，谁先跑完看 CPU 调度心情；
> 2. **无边界内存爆炸**：没有背压控制，拉取速度远大于写库速度，瞬间拉起 10 万个 Goroutine 打爆数据库连接池与内存；
> 3. **严重丢单**：主循环不等 `go processOrder(r)` 跑完就直接 `Commit` 了 Offset，进程一旦崩溃或某个 Goroutine 写库失败，消息彻底丢失！

**正确提速姿态**：
- **默认最稳方案**：每个 Partition 分配 1 个串行处理协程（`franz-go` 支持 `EachPartition` 并发处理不同分区，而单分区内按 Offset 严格串行），既保序又安全；
- **进阶高吞吐方案**：如果单分区内只有少量同 Key 消息需要保序、其余大部分是不同 `order_id`，可以在内存里开固定数量的 `N` 个 Worker Channel，按 `hash(r.Key) % N` 投递给对应 Worker（保证同 `order_id` 永远进同一个 Worker 串行执行），并且**必须等待当前批次全部 Worker 完成并校验无误后再统一 Commit Offset**！

---

### 3.4 消费者幂等性（Idempotency）工程落地三板斧

要实现幂等，前提是**每条消息在诞生时（Producer 侧）就必须携带一个全局唯一的业务事件编号 `event_id`**（例如 `UUIDv7`（按时间有序的全局唯一 ID）或 `orderID + ":" + eventType`，注意：**绝对不能用 Kafka 的 `(partition, offset)` 当唯一业务键**，因为如果生产者超时重试或在 Outbox 重发了同一笔业务，它在 Kafka 里会产生两个不同的 Offset！）。

有了全局唯一的 `event_id`，生产环境最常用的幂等实现有三种：

| 方案 | 核心实现机制 | 可靠性等级 | 适用场景与注意边界 |
| :--- | :--- | :---: | :--- |
| **方案 1：数据库唯一去重表（黄金标准！）**<br/>*（项目二 `FlashFlow V2` 采用此方案）* | 在 PostgreSQL 里建一张 `consumed_events(event_id TEXT PRIMARY KEY, consumed_at TIMESTAMPTZ)`。**在同一个 DB 事务里**：先 `INSERT INTO consumed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING`；若影响行数为 `0`，说明已经消费过，直接跳过提交 Offset；若为 `1`，再执行扣库存/建订单，最后一起 `COMMIT`！ | ⭐⭐⭐⭐⭐<br/>**原子强一致** | **涉及资金、库存、订单落库的核心业务必选！** 去重记录和业务变更同生共死（要么一起成功，要么一起回滚），零竞态漏洞！ |
| **方案 2：业务状态机条件更新（天然幂等）** | 不需要额外去重表，利用业务状态单向流转做原子条件更新：<br/>`UPDATE orders SET status = 'PAID', paid_at = NOW() WHERE id = $1 AND status = 'PENDING'`<br/>检查 `RowsAffected() == 0` 即知已经支付过（或状态已流转），直接视为幂等成功。 | ⭐⭐⭐⭐⭐<br/>**零额外表开销** | 非常适合**单向状态变更**（支付回调、发货、关单）；但对于“给余额加 100 元”这种累加操作无法仅靠状态机去重，仍需结合方案 1。 |
| **方案 3：Redis `SET key 1 NX EX 86400`** | 消费前先执行原子加锁去重。如果 Key 已存在则跳过。 | ⭐⭐⭐<br/>**非同事务，有边界坑** | 适合**非核心发短信、发推送、写日志**等无强事务数据库场景。**坑点**：如果 Redis `SET NX` 写入成功，但紧接着写 PostgreSQL 报错崩溃，下次重试时 Redis 里 Key 还在会被误判为“已消费”而漏处理！必须在业务失败时主动 `DEL` 该 Key（且仍要容忍删 Key 失败的极端情况）。 |

> **本节 `lab01` 设计巧思**：为了让你哪怕只启动 `--profile mq`（不强依赖 PostgreSQL）也能跨多个 Consumer 进程真实体验“共享唯一索引幂等拦截”，我们在 `lab01` 中使用操作系统内核级原子文件排他创建（`os.OpenFile(..., os.O_CREATE|os.O_EXCL)`）封装了 `idempotency.FileStore` 来 1:1 模拟 PostgreSQL `PRIMARY KEY` 的原子唯一约束！等进入 `M2-T7` `FlashFlow V2` 时，你会看到完全一致的接口无缝切换为 PostgreSQL `consumed_events` 表。

**生产级 PostgreSQL 同事务幂等消费核心代码示范（直连 Stage 2B 的 `pgx/v5` 知识）**：

```go
// ConsumeOrderCreatedTx 在同一个 PostgreSQL ACID 事务中原子完成“幂等去重 + 业务落库”
func ConsumeOrderCreatedTx(ctx context.Context, pool *pgxpool.Pool, evt OrderEvent) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) // 若中途返回错误，去重记录与业务变更一起自动回滚！

	// Step 1: 尝试向去重表插入 event_id；利用主键冲突实现并发零竞态的原子去重
	tag, err := tx.Exec(ctx,
		`INSERT INTO consumed_events (event_id, consumer_group, consumed_at)
		 VALUES ($1, $2, NOW())
		 ON CONFLICT (event_id) DO NOTHING`,
		evt.EventID, "order-fulfill-group",
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// 已经消费过！直接安全返回 nil，让外层消费者放心地 Commit Offset
		return nil
	}

	// Step 2: 首次消费才执行真正业务（例如核销库存/更新订单状态）
	if _, err := tx.Exec(ctx,
		`UPDATE orders SET status = 'FULFILLED', updated_at = NOW() WHERE id = $1`,
		evt.OrderID,
	); err != nil {
		return err // 报错触发 defer tx.Rollback，连同刚才的 consumed_events 一并回滚！
	}

	// Step 3: 一起提交——要么全成功，要么全回滚，绝不会出现“记了去重却没履约”！
	return tx.Commit(ctx)
}
```

---

### 3.5 失败分级重试与死信队列（DLQ）：绝不让一条“毒丸消息”卡死全分区

假设消费过程中，处理器返回了一个 `error`。这时候你面临一个两难抉择：
- **如果不 Commit Offset 直接卡住重试**：万一这是一条**格式损坏的 JSON 脏数据（俗称“毒丸消息 Poison Pill”）**，你重试一万遍它还是解析失败，结果整个 Partition 永远卡死在 Offset `42`，后面 50 万条正常用户的订单全部积压雪崩！
- **如果直接打印一行日志就 Commit 跳过**：万一是因为 PostgreSQL 刚好重启闪断了 2 秒（**瞬时故障**），直接跳过就导致用户订单永久丢失！

**生产级标准解法：错误显式分类 + 有限退避重试 + 死信队列（Dead Letter Queue，简称 DLQ）**！

```mermaid
flowchart TD
    Msg["收到一条 Kafka Record<br/>(Topic: lab01.orders)"] --> Decode["Step 1: JSON 解码与字段校验"]
    Decode -- "解析失败 / 金额 <= 0<br/>(不可重试: 毒丸错误)" --> DLQ["投递到死信主题<br/>lab01.orders.dlq<br/>(携带原 Offset/Partition/错误原因 Header)"]
    Decode -- "合法事件" --> Dedup["Step 2: 检查幂等去重存储<br/>(event_id 是否已处理?)"]
    Dedup -- "已存在 (Duplicate)" --> Commit["记录 Skip 日志<br/>→ 手动 Commit Offset ✅"]
    Dedup -- "首次消费" --> Biz["Step 3: 执行核心业务逻辑"]
    Biz -- "成功" --> Commit
    Biz -- "瞬时错误 (超时/DB 抖动)<br/>尝试次数 < MaxRetries(3)" --> Backoff["指数退避等待<br/>(200ms → 400ms → 800ms)<br/>尊重 ctx.Done()"] --> Biz
    Biz -- "瞬时错误超过最大重试次数" --> DLQ
    DLQ -- "确认 DLQ 写入成功后!" --> Commit
    DLQ -- "连 DLQ 都写失败(Broker 不可用)" --> NoCommit["❌ 不 Commit，等待恢复/告警"]

    style DLQ fill:#fce8e6,stroke:#d93025
    style Commit fill:#e6f4ea,stroke:#1e8e3e
```

**牢记 DLQ 的 4 条生产工程铁律**：
1. **DLQ 本身就是一个普通的 Redpanda/Kafka Topic**（命名惯例：`<原Topic名>.dlq`，如 `lab01.orders.dlq`）；
2. **往 DLQ 发消息时，必须往 `Record.Headers` 写入完整案发现场元数据**：原 Topic、原 Partition、原 Offset、失败原因、失败时间戳、尝试次数——否则半夜报警响了，值班工程师打开 Console 看到一条死信根本不知道它从哪来、为什么死！
3. **必须等 DLQ 同步发送确认成功（`ProduceSync` 无报错）后，才能 Commit 原 Topic 的 Offset！** 否则死信没存住、原消息又跳过了，依然会丢数据。
4. **DLQ 不是垃圾桶，必须配监控告警**！一旦 `*.dlq` 的消息数大于 0，立刻推送钉钉/飞书/值班告警平台通知，工程师修完 Bug 后写小脚本或用工具把 DLQ 里的消息修复重放回主 Topic。

---

### 3.6 `twmb/franz-go` 生产级客户端代码逐行解剖

#### 为什么选 `twmb/franz-go`？
Go 生态有 4 个常见 Kafka 客户端，先一眼看清选型理由：
- `confluent-kafka-go`：底层封装 C 库 `librdkafka`，**强依赖 CGO**——在 Windows 开发机编译和 Docker 交叉编译极其痛苦，直接排除；
- `IBM/sarama`：老牌纯 Go 库，但历史包袱极重、API 繁琐反直觉，新版 Kafka 协议跟进慢；
- `segmentio/kafka-go`：API 简单，但高级特性（如增量协作 Rebalance、事务、完整管理 API）支持偏弱；
- **`twmb/franz-go`（本仓库唯一钦定）**：100% 纯 Go（Windows 零痛编译）、Kafka 协议覆盖度全社区第一、默认开启幂等写与协作粘性 Rebalance、性能与内存分配极其克制，且自带 `kadm` 管理包（方便代码里直接建 Topic、查 Lag）。

#### 1. 生产级 Producer 核心写法（带 `AllISRAcks`、压缩与同步确认）

```go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

func newProducer(brokers []string) (*kgo.Client, error) {
	return kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		// 1. 生产防丢底线：要求 Leader 及所有 ISR 副本落盘确认（同时自动开启幂等写）
		kgo.RequiredAcks(kgo.AllISRAcks()),
		// 2. 开启 Snappy 压缩：大幅降低网络带宽与 Broker 磁盘占用，CPU 消耗极低
		kgo.ProducerBatchCompression(kgo.SnappyCompression()),
		// 3. 限制发送总重试超时，避免 Broker 长时间失联时调用方无限挂起
		kgo.RecordDeliveryTimeout(10*time.Second),
	)
}

func sendOrderEvent(ctx context.Context, client *kgo.Client, topic, orderID string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	rec := &kgo.Record{
		Topic: topic,
		// 关键：用 orderID 作为 Key，确保同一笔订单的所有状态事件落入同一个 Partition 保证局部有序
		Key:   []byte(orderID),
		Value: raw,
		// 生产好习惯：在 Header 中放事件类型/追踪 ID，无需反序列化 Body 即可路由或追踪
		Headers: []kgo.RecordHeader{
			{Key: "content-type", Value: []byte("application/json")},
		},
	}

	// ProduceSync 同步阻塞直到拿到 Broker ACK（适合订单/支付等强可靠场景）
	// 若是超高吞吐日志埋点，才改用异步 client.Produce(ctx, rec, callback)
	if err := client.ProduceSync(ctx, rec).FirstErr(); err != nil {
		return fmt.Errorf("produce sync to %s: %w", topic, err)
	}

	slog.Info("event produced",
		"topic", rec.Topic,
		"partition", rec.Partition,
		"offset", rec.Offset,
		"key", string(rec.Key),
	)
	return nil
}
```

#### 2. 生产级 Consumer 完整骨架（手动 Commit + Rebalance 安全防护 + 优雅退出）

请逐行细读下面这段代码里的**每一个 Option 和注释**——这是你未来写所有 Go Kafka 消费者的标准黄金模板：

```go
package main

import (
	"context"
	"errors"
	"log/slog"
	"os/signal"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

func runConsumer(brokers []string, groupID, topic string) error {
	// 1. 监听 Ctrl+C (SIGINT) 与 Docker/K8s 停机信号 (SIGTERM)，用于优雅退出
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(groupID),
		kgo.ConsumeTopics(topic),
		// 2. 新消费组首次启动无已提交 Offset 时，从分区最开头(0)消费，避免漏掉先发进来的历史消息
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		// 3. 生产生死线：彻底关闭自动提交！改为“处理成功后再手动 CommitRecords”
		kgo.DisableAutoCommit(),
		// 4. 关键防护：Poll 期间禁止后台静默触发 Rebalance 抢走正在处理的分区，
		//    处理完本批后必须配对调用 client.AllowRebalance()！
		kgo.BlockRebalanceOnPoll(),
		// 5. Rebalance 发生前（分区被回收前）的兜底钩子：把已标记但未刷出的位点强制提交，减少重复消费窗口
		kgo.OnPartitionsRevoked(func(c context.Context, cl *kgo.Client, revoked map[string][]int32) {
			slog.Warn("partitions revoked by rebalance", "revoked", revoked)
			if err := cl.CommitUncommittedOffsets(c); err != nil {
				slog.Error("commit on revoke failed", "err", err)
			}
		}),
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, assigned map[string][]int32) {
			slog.Info("partitions assigned", "assigned", assigned)
		}),
	)
	if err != nil {
		return err
	}
	// 6. Close() 会主动向 Broker 发送 LeaveGroup，让剩余消费者毫秒级立刻触发 Rebalance 接管分区！
	defer client.Close()

	for {
		// 阻塞拉取下一批消息；收到 ctx 取消时会立即返回
		fetches := client.PollFetches(ctx)
		if fetches.IsClientClosed() || errors.Is(fetches.Err(), context.Canceled) {
			slog.Info("consumer shutting down cleanly")
			return nil
		}

		// 检查拉取阶段的分区级错误（不要直接崩溃整个进程，记日志后继续交由框架重连）
		fetches.EachError(func(t string, p int32, err error) {
			slog.Error("fetch error", "topic", t, "partition", p, "err", err)
		})

		// 按分区遍历本批消息（保证单分区内按 Offset 严格有序处理）
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			for _, rec := range p.Records {
				// 业务处理（内含幂等去重 + 重试 + DLQ 路由）
				if err := handleRecord(ctx, rec); err != nil {
					// 如果连 DLQ 都写失败或 ctx 已取消，立刻中止本分区提交，等待重启/恢复重消费
					slog.Error("stop committing partition due to fatal error",
						"partition", rec.Partition, "offset", rec.Offset, "err", err)
					return
				}

				// 仅在单条业务（或 DLQ 投递）真正成功后，显式提交该条记录的 Offset！
				// （高吞吐场景可按整个 Partition 批次末尾 CommitRecords 一次，减少网络 RTT）
				commitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := client.CommitRecords(commitCtx, rec)
				cancel()
				if err != nil {
					slog.Error("commit record failed", "partition", rec.Partition, "offset", rec.Offset, "err", err)
					return
				}
			}
		})

		// 关键配对调用：本批已处理并提交完毕，放行挂起的 Rebalance！
		client.AllowRebalance()
	}
}

func handleRecord(_ context.Context, _ *kgo.Record) error { return nil }
```

> **代码精髓点睛（面试官最爱问的细节）**：
> - 注意 `CommitRecords` 里我们传入的是 **`context.WithTimeout(context.Background(), 5*time.Second)`** 而不是外层已经被取消的 `ctx`！为什么？因为如果刚好在“业务刚写完 PostgreSQL、准备 Commit Offset 的最后一毫秒”你按下了 `Ctrl+C`（`ctx` 变 Cancelled），用外层 `ctx` 会导致 Commit 直接取消失败、白白多触发一次重复消费；用独立的短超时 `commitCtx` 可以把刚刚完成的这一笔精准提交干净，再体面退出！
> - 完整可运行且经过 `go test -race` 与真实 Redpanda 验证的工程代码，请直接查看配套的 [`labs/lab01-redpanda-zero-to-one/`](./labs/lab01-redpanda-zero-to-one/README.md)！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：开启 `BlockRebalanceOnPoll()` 却忘了在循环末尾调用 `AllowRebalance()`
- **❌ 错误做法**：加了 `kgo.BlockRebalanceOnPoll()`，结果在循环里提前 `continue` 或根本没写 `client.AllowRebalance()`。现象极其诡异：**新消费者加进来后，整个 Consumer Group 永远卡死在 Rebalance 中，所有分区彻底停止消费！**
- **✅ 正确做法**：只要启用了 `BlockRebalanceOnPoll()`，就必须确保每一轮 `PollFetches` 之后（包括 `continue` 分支，可以用一个辅助函数 + `defer client.AllowRebalance()`）**100% 配对调用 `client.AllowRebalance()`**。

### 坑 2：用 Go 进程内存 `map` 做消费者幂等去重
- **❌ 错误做法**：在消费者里定义一个全局变量 `var seen = map[string]bool{}` 来判断 `event_id` 是否处理过。看似本地跑单进程测试完美通过，结果上线后只要**进程重启发版**或者 **Rebalance 把该分区交给了另一台容器实例（Pod）**，新机器的内存 `map` 是空的，直接触发重复扣款！而且进程不重启时 `map` 还会无限膨胀导致 OOM！
- **✅ 正确做法**：幂等去重状态**必须存放在跨进程共享的持久化存储中**（首选 PostgreSQL `consumed_events` 唯一约束与业务同事务，次选带 TTL 的 Redis）。

### 坑 3：单条消息处理卡太久，触发“幽灵无限 Rebalance 死循环”
- **❌ 错误做法**：一条消息里的业务逻辑调用了第三方慢接口（没设超时，一卡就是 10 分钟），超过了消费者组的 **`RebalanceTimeout` / `MaxPollInterval`（默认几分钟）**。Broker 协调器判定该消费者已假死，强制把它踢出组并触发 Rebalance 把分区交给 `Worker-2`；`Worker-2` 拉到同一条慢消息又卡住 10 分钟再被踢出……整个集群陷入**无限重试 + 无限 Rebalance 风暴**！
- **✅ 正确做法**：
  1. 消费者处理单条消息必须严格设置 `context.WithTimeout`（如 `5s ~ 15s`），绝不无限阻塞；
  2. 通过 `kgo.FetchMaxBytes` / `PollRecords(ctx, 50)` 控制单次拉取的批大小，确保“单批总耗时”远小于会话/拉取超时上限。

### 坑 4：先写业务数据库，再直接同步发 Kafka（双写不一致伏笔！）
- **❌ 错误做法**：在 `OrderService.CreateOrder` 里写：
  ```go
  // ❌ 看似正常，实则生产大雷！
  if err := repo.InsertOrder(ctx, order); err != nil {
      return err
  }
  // 如果代码执行到这里，进程突然崩溃，或者 Redpanda 闪断报错：
  // 订单已经在 PostgreSQL 里落库了，但 MQ 里永远没有这条消息！下游履约/库存永远不知道！
  if err := producer.ProduceSync(ctx, orderEvent).FirstErr(); err != nil {
      return err
  }
  ```
  你可能会想：“那我先发 MQ，再写 DB 不行吗？”——也不行！如果先发完 MQ 成功了，写 DB 却因为余额不足/约束冲突回滚了，下游就会收到一条“幽灵订单事件”去给根本不存在的订单发货！
- **✅ 正确做法（预告下一篇核心架构！）**：彻底解决“写 DB + 发 MQ”双写不一致的工业界标准方案叫 **Transactional Outbox（本地消息表）**——在同一个 PostgreSQL 事务里同时写入 `orders` 表和 `outbox_events` 表，再由后台 Relay 进程扫描 `outbox_events` 投递到 Redpanda！下一篇 **`02-distributed-consistency-and-locks.md`（`M2-T5b`）** 会手把手带你完整实现它！

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 关键工程权衡矩阵

| 决策点 | 选项 A | 选项 B | 架构师选型建议 |
| :--- | :--- | :--- | :--- |
| **Producer 发送模式** | `ProduceSync`（同步等待 ACK） | `Produce`（异步批量 + 回调） | 订单、支付、Outbox 中继等**严禁丢消息场景选 `ProduceSync`**（可配合多 Goroutine 并发调 `ProduceSync`，`franz-go` 底层会自动合并成 Batch 批量发，吞吐同样极高！）；仅日志埋点/监控指标用纯异步 `Produce`。 |
| **Offset 提交粒度** | 每条记录 `CommitRecords(ctx, rec)` | 每个 Partition 批次末尾 Commit 一次 | 本地学习/极低 QPS 场景每条 Commit 最直观；中高吞吐生产场景推荐**按批次（如每 50 条或每分区一批）处理完后批量 `CommitRecords` 一次**，减少对 Broker 的网络往返，哪怕宕机最多重复一小批（靠幂等兜底）。 |
| **重试队列方案** | 消费协程内短时指数退避（毫秒~秒级） | 独立延迟重试 Topic（如 1min / 5min / 30min） | 瞬时网络抖动用**内存内 2~3 次短退避（总计 < 2s）**，超限进 DLQ；切忌在消费协程里 `time.Sleep(5 * time.Minute)` 阻塞整个分区！需要分钟级延迟重试时，应投递到延迟队列或由独立重试服务处理。 |

### 5.2 AI 生成 Go Kafka / `franz-go` 代码审查哨兵

> 如果你让 AI 帮你生成 Go 消息队列代码，**以下 4 个隐蔽致命 Bug 出现率超过 80%，审代码时必须逐行排查**：
> 1. **依赖默认自动提交却以为自己是手动提交**：AI 写 `franz-go` 消费者时经常漏写 **`kgo.DisableAutoCommit()`**，导致代码里即使写了 `CommitRecords`，后台依然在偷偷自动提交 Offset，处理报错照样丢消息！（排查关键词：`DisableAutoCommit`）
> 2. **在 `fetches.EachRecord` 里随手写 `go handle(r)` 并发处理**：这是 AI 最爱写的“看起来高性能”的灾难代码——直接摧毁顺序性、引发 Goroutine 泄漏并在处理完成前就 Commit 了 Offset！（排查关键词：消费循环内禁止无控制 `go func`）
> 3. **遇到错误直接 `return` 或 `log.Fatal`，或者不区分毒丸直接死循环**：AI 生成的 Demo 要么遇到一条坏 JSON 直接 `log.Fatal` 把整个线上服务弄挂（导致容器编排系统陷入 `CrashLoopBackOff` 反复崩溃重启循环），要么不送 DLQ 也不 Commit 卡死整个分区！（排查关键词：区分解析/校验错误 vs 瞬时错误 + DLQ）
> 4. **忘记 `defer client.Close()` 或把 `ctx` 直接传进退出前的 `CommitRecords`**：忘了 `Close()` 会导致进程停机后 Broker 要傻等 45 秒 `SessionTimeout` 才把分区交给其他实例（造成 45 秒消费中断）；传已取消的 `ctx` 给最后一次 Commit 会导致优雅停机时最后一批消息白白重复消费！

---

## 6. 动手实验：完整通关 `Mini-Lab 1`（强烈建议现在就做！）

现在立刻进入配套的工程化实验目录 **[`labs/lab01-redpanda-zero-to-one/`](./labs/lab01-redpanda-zero-to-one/README.md)**，亲手完成 **5 大沉浸式实验**（详细命令与预期输出见实验手册）：

1. **实验 1（自动化单元测试 + `-race` 验证）**：不启动 Docker 即可跑通 `go test -race -v ./...`，验证并发幂等拦截、毒丸直进 DLQ、瞬时故障退避重试与超限转 DLQ 的完整逻辑；
2. **实验 2（分区路由 & 局部保序对比）**：用 `producer` 分别以带 `Key=order_id` 和 `-no-key` 发送同一订单的 5 个生命周期事件，在 Redpanda Console (`:8085`) 亲眼验证“有 Key 严保序、无 Key 乱序”；
3. **实验 3（多消费者扩容 & 亲手杀节点观察 Rebalance）**：同时打开 2~3 个 PowerShell 终端运行同一 `GroupID` 的消费者，在生产 `burst` 60 条洪峰期间，**亲手 `Ctrl+C` 杀掉一个消费者**，肉眼观察分区如何在毫秒级自动迁移接管且 Console 里 `Lag` 平稳清零；
4. **实验 4（At-least-once 崩溃重投 & 跨进程幂等护盾）**：用 `-mode crash-before-commit` 故意让 `worker-A` 在处理完业务但 Commit Offset 之前崩溃退出，对比 `-idempotent=false`（灾难重复履约！）与 `-idempotent=true`（另一进程 `worker-B` 精准拦截重复事件！）；
5. **实验 5（毒丸注入 & 死信队列 DLQ 现场）**：向主 Topic 注入损坏 JSON 和负数金额毒丸，亲眼确认正常订单丝毫不受阻塞，且在 Redpanda Console 的 **`lab01.orders.dlq`** 中看到附带完整诊断 Header（原分区、原偏移量、错误原因）的死信记录！

---

## 7. 思考题与自测（Check Your Understanding）

1. **宕机与提交顺序题**：在 `runConsumer` 中，如果你把 `client.CommitRecords` 放到了写数据库**之前**，遇到消费者崩溃会发生什么？如果放到写数据库**之后**，遇到崩溃又会发生什么？为什么生产系统宁愿承受后者也不选前者？
2. **并发与保序设计题**：你的订单 Topic `order.events` 有 3 个分区，每条消息都以 `order_id` 为 Key。现在单机单个消费者实例处理每条消息需要 `50ms`（主要是写 DB），导致 1 个分区最高只能跑 20 TPS，Lag 开始堆积。假设暂时不能增加 Partition 数量，你能否在**单消费者进程内用 Go 并发把吞吐提高 10 倍，同时依然严格保证同一笔 `order_id` 的事件绝不乱序、且绝不丢消息**？请画出或写出核心设计思路。
3. **毒丸与重试边界题**：消费订单消息时遇到了下面两种报错：① `json: cannot unmarshal string into Go struct field OrderEvent.amount_cents of type int64`；② `dial tcp 127.0.0.1:5432: i/o timeout`。请问这两种报错应该分别采用什么处理策略？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **宕机与提交顺序参考思路**：
   - **先 Commit 再写 DB**：如果在 Commit 之后、DB 落库之前崩溃，书签已经永久往前挪了，重启后这条订单直接被跳过，**造成不可逆的永久丢单（At-most-once）**；
   - **先写 DB 再 Commit**：如果在 DB 落库之后、Commit 之前崩溃，重启后这条消息会被重新投递（**At-least-once 重复消费**）。
   - **为什么必选后者**：因为**“丢单”在业务上是无法自动挽回的灾难**（用户付了钱却没生成订单）；而**“重复投递”可以通过消费者幂等去重（如唯一索引）100% 消除副作用**！两害相权取其轻，因此“先落库再 Commit + 幂等”是全行业铁律。
2. **单进程内并发保序提速参考思路**：
   - **核心模式：按 Key 哈希分片的固定 Worker Pool + 批末同步屏障（Sync Barrier）**：
     1. 消费者进程内预启动固定 `N` 个（如 `16` 个）Worker Goroutine，每个 Worker 独占一个带缓冲通道 `ch[i]`；
     2. 每次 `PollFetches` 拿到一批消息（比如 200 条）后，按 `idx := fnv32(rec.Key) % N` 把每条消息路由到对应的 `ch[idx]`。这样**同一个 `order_id` 的所有消息必然按原顺序进入同一个 Worker 通道并被串行执行**，而不同 `order_id` 之间由 16 个 Worker 真并行写库，吞吐轻松提速 10 倍！
     3. 用 `sync.WaitGroup` 等待本批 200 条全部执行完毕（且失败条目已按策略转入 DLQ）后，主循环再统一对该批最大 Offset 调用一次 `CommitRecords`，最后调用 `AllowRebalance()`！绝不会出现“未处理完就提前 Commit”的丢单漏洞。
3. **错误分类策略参考思路**：
   - **报错 ①（JSON 类型不匹配）属于确定性/不可重试错误（毒丸消息）**：这是消息内容本身就损坏了，就算重试 100 次结果 100% 还是失败。策略是**零重试、立刻附加诊断 Header 路由到 DLQ 并 Commit 原 Offset**，同时报警排查上游生产者的序列化 Bug。
   - **报错 ②（PostgreSQL 连接超时）属于瞬时基础设施故障（可重试错误）**：数据库可能正在做主从切换或瞬间抖动，几百毫秒后就会恢复。策略是**带抖动的短时指数退避重试**（如 200ms → 400ms → 800ms）；若重试 3 次后依然失败，说明 DB 可能长时间宕机，此时**高危场景可选择暂停拉取/进入熔断退避等待 DB 恢复（不盲目全灌进 DLQ）**，或者在确认仅单条触发异常时转入 DLQ 供后续重放。

</details>

---

> **下一站预告（`M2-T5b`）**：学完 `01a`、`01b` 并亲手跑通 `lab01` 后，你已经掌握了消息队列本身的全部生产级内功。但别忘了我们在坑 4 中留下的终极悬念——**“在 `OrderService` 里既要写 PostgreSQL 订单表、又要往 Redpanda 发事件，怎么保证两者绝不出现‘一边成功、一边失败’的双写不一致？”**  
> 下一篇 **`02-distributed-consistency-and-locks.md`** 将带你攻克 **Redis + Lua 原子预扣、分布式锁陷阱与 Transactional Outbox（本地消息表）**，彻底打通通往 `FlashFlow V2` 的最后一块分布式拼图！
