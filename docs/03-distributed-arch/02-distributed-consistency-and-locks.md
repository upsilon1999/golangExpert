# 02 — 分布式一致性、Redis + Lua 原子预扣、分布式锁与 Transactional Outbox

> **所属阶段**：Stage 3A（下）— 分布式一致性与并发安全  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [01b — MQ 工程可靠性、消费者幂等性、死信队列与 `twmb/franz-go` 生产实战](./01b-mq-reliability-idempotency-and-franz-go.md)
> - [03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md)
> - [04a — Redis 核心原理与高并发缓存架构模式](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md)  
> **下一篇**：[03 — 微服务拆分边界、Protobuf 演化与 gRPC 生产实战](./03-grpc-and-service-boundaries.md)  
> **配套实验**：[Mini-Lab 2 — Redis+Lua、分布式锁、Outbox 与 gRPC 级联取消实战](./labs/lab02-outbox-and-grpc/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从物理网络边界出发，讲清**为什么分布式环境里没有免费的跨库 ACID 事务**，并能在高并发业务中合理权衡强一致性与最终一致性。
- [ ] 能够独立编写基于 **Redis + Lua（`redis.NewScript` / `EVALSHA`）** 的原子秒杀预扣与幂等回补脚本，并解释它为何能从根本上消灭 `GET → 判断 → DECR` 带来的超卖竞态。
- [ ] 能够逐层拆解 **Redis 分布式锁的 4 大经典生产陷阱**（死锁、误删他人锁、业务超时需 Watchdog 续期、主从切换丢锁与 Fencing Token 兜底），拒绝把分布式锁当“万能银弹”。
- [ ] 能够用时序图证伪“直接双写 DB + MQ”，并亲手落地 **Transactional Outbox（本地消息表）+ `FOR UPDATE SKIP LOCKED` 轮询中继器**，彻底打通数据库与 Redpanda 之间零丢单、零幽灵事件的闭环。
- [ ] 能够运用 **Saga 补偿思维** 设计跨服务长链路失败回滚，并识别 AI 生成分布式锁 / Lua / Outbox 代码中的 4 类隐蔽高危 Bug。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：做前端时，你最多同时调两个后端 API——如果第一个 `POST /deduct-stock` 成功了，第二个 `POST /create-order` 突然断网超时了，浏览器绝不会神奇地帮你“自动撤销第一个接口”！  
> 进入后端分布式世界后，当你把**单体 PostgreSQL 里的 `BEGIN ... COMMIT`** 拆成 **Redis + PostgreSQL + Redpanda（或多个微服务）** 时，你立刻就会面临一模一样的“半成功灾难”。这一章就是教你如何用工业界最经得起考验的四件套（**Redis Lua、分布式锁、Outbox、Saga**）把“半成功灾难”关进笼子里。

| 维度 | TypeScript / 前端 / 单体心智 | Python / 单体后端直觉 | Go 分布式后端生产心智 |
| :--- | :--- | :--- | :--- |
| **共享状态防并发修改** | 单线程 Event Loop，`let stock = 10; if (stock > 0) stock--` 不会插队 | 单进程可用 `threading.Lock`，或依赖数据库单库事务 | 多台 Go 容器并发访问同一个 Redis，**`sync.Mutex` 只能锁住本机内存，跨进程彻底失效**；必须靠 Redis 单线程 Lua 脚本或分布式锁/DB 唯一约束 |
| **多步写操作原子性** | `await apiA(); await apiB();` 出了错只能弹窗让用户刷新 | 单体 PostgreSQL 里用 `with conn.transaction():` 一把全成功或全回滚 | **跨系统（Redis + PG + MQ）不存在免费原子事务**；必须拆成“单系统内强原子（Lua / PG 事务）+ 跨系统可靠异步接力（Outbox + 幂等）+ 失败逆向补偿（Saga）” |
| **数据库写完发事件** | 写完库顺手调个 `mq.publish(event)`，觉得写进 `try/catch` 就稳了 | 习惯在 ORM Commit 后直接发 Celery/Kafka 任务 | **严禁直接双写 DB + MQ！** DB 成功与 MQ 成功之间永远有崩溃/断网时间窗；生产标准解法是 **Transactional Outbox（本地消息表）** |
| **超时与半失败** | 请求 504 就当失败 | 捕获 `TimeoutError` 就认为对方没执行 | **分布式超时 = 状态未知（Unknown）**！对方可能没收到，也可能早就扣款成功了只是回包丢在路上；一切重试与补偿都必须天生**幂等** |

---

## 3. 核心原理深度剖析

### 3.1 为什么分布式环境没有“免费跨库 ACID”？

在 Stage 2 的 [03b — PostgreSQL 事务与行锁](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) 中，一切都很美好：你在同一个 PostgreSQL 实例里执行 `BEGIN` → 扣减 `inventory` → 插入 `orders` → `COMMIT`，数据库引擎用**预写日志（WAL）**和行锁帮你保证了铁一般的 **ACID（原子性、一致性、隔离性、持久性）**。

但是回忆一下项目二 `FlashFlow V1` 压测报告里的惨状：当 1000 个并发秒杀请求同时抢同一款爆品时，所有人都堵在 PostgreSQL 的同一行行锁 `SELECT ... FOR UPDATE` 上，数据库连接池瞬间打满、RT 飙到秒级！  
于是我们在 `FlashFlow V2` 引入了 **Redis 抗写热点** 和 **Redpanda 异步削峰**。架构瞬间从“单库事务”变成了**跨三个独立网络节点**的协作：

```mermaid
flowchart LR
    API["Order API (Go)"] -- "① 网络调用 1" --> Redis[("Redis 7<br/>预扣库存")]
    API -- "② 网络调用 2" --> PG[("PostgreSQL 16<br/>写入订单")]
    API -- "③ 网络调用 3" --> MQ[("Redpanda MQ<br/>发送履约事件")]

    style Redis fill:#fce8e6,stroke:#d93025
    style PG fill:#e8f0fe,stroke:#1967d2
    style MQ fill:#fef7e0,stroke:#f9ab00
```

**物理现实残酷得让人清醒**：
1. Redis、PostgreSQL、Redpanda 是**三台不同的进程/机器**，彼此之间通过**随时可能丢包、超时、断连的 TCP 网络**通信；
2. Go 进程本身也可能在 ① 成功、② 成功、③ 还没发出的那一微秒，因为机器断电或 K8s OOM（Out of Memory，内存溢出）被操作系统瞬间杀死；
3. 这就是分布式领域著名的 **CAP 定理（CAP Theorem）** 的工程直觉：在分布式系统中，**网络分区（Partition Tolerance，即节点间网络抖动/断连）是不可避免的物理现实**；一旦发生网络抖动，你只能在 **CP（强一致性，宁可拒绝服务也不允许脏/延迟数据）** 和 **AP（高可用，先接受请求再通过后台补偿达成最终一致）** 之间做权衡。
4. **有人会问：“那为什么不用两阶段提交（2PC，Two-Phase Commit）强行做跨库 ACID？”**
   - **通俗类比**：2PC 就像班长组织 3 个同学去春游——阶段一（Prepare）先问每个人“明天都能去吗？能去就把日程锁死不许接别的安排”；等所有人都回复“锁死了”之后，阶段二（Commit）再统一发令“正式出发！”。
   - **在高并发互联网系统里为什么几乎不用 2PC？**
     1. **锁持有时间翻倍导致吞吐雪崩**：在整个网络往返期间，PostgreSQL 的行锁一直死死占着不放，高并发秒杀瞬间锁死；
     2. **单点阻塞风险**：如果协调者在阶段一和阶段二之间崩溃，所有参与者都会处于“不知道该提交还是回滚”的僵死态；
     3. **生态不兼容**：Redis 和 Redpanda 压根就不支持传统关系数据库的跨库 XA（分布式事务标准协议）/ 2PC 协议！

> **架构师核心原则（BASE 理论直觉）**：高并发互联网核心链路追求 **基本可用（Basically Available）+ 最终一致性（Eventual Consistency）**——**把强原子性收敛在单个存储内部（单条 Redis Lua 脚本、单个 PG 本地事务），跨系统边界则用“Outbox 可靠投递 + 消费端幂等 + Saga 失败补偿”缝合！**

---

### 3.2 Redis + Lua 原子预扣防超卖（从根源消灭 TOCTOU）

#### 3.2.1 痛点现场：为什么 Go 里写 `GET → 判断 → DECRBY` 必然超卖？

零后端经验的同学刚把库存搬到 Redis 时，十有八九会写出下面这段“看起来毫无破绽”的代码：

```go
// ❌ 反面教材：在并发下 100% 必然超卖！
stock, _ := rdb.Get(ctx, "seckill:stock:SKU-1001").Int()
if stock < qty {
    return ErrOutOfStock
}
// 💥 致命时间窗（TOCTOU：Time-of-Check to Time-of-Use）就在这里！
rdb.DecrBy(ctx, "seckill:stock:SKU-1001", int64(qty))
```

为什么会超卖？因为 `Get` 和 `DecrBy` 是**两次独立的网络请求（两次 RTT）**！看看下面这张时序图：

```mermaid
sequenceDiagram
    participant G1 as Goroutine 1 (用户A)
    participant G2 as Goroutine 2 (用户B)
    participant R as Redis (库存=1)

    G1->>R: 1. GET stock
    R-->>G1: 返回 1（G1 认为有货！）
    G2->>R: 2. GET stock（在 G1 还没扣之前插队！）
    R-->>G2: 也返回 1（G2 也认为有货！）
    G1->>R: 3. DECRBY stock 1
    R-->>G1: 库存变为 0（用户A下单成功）
    G2->>R: 4. DECRBY stock 1
    R-->>G2: 库存变为 -1（💥 用户B也下单成功，严重超卖！）
```

在 `lab02` 的单元测试 `TestNaiveDeductCausesOverselling` 和实机 `redis-demo` 中，初始库存 `10`，只要 `60~80` 个并发同时打进来，这种非原子写法瞬间就会把库存扣成 `-50`！

#### 3.2.2 为什么 Redis 的 `MULTI / EXEC` 事务救不了你？

很多前端/Python 工程师会想：“Redis 不是有事务 `MULTI / EXEC` 吗？”
- **局限 1**：Redis 的 `MULTI / EXEC` 只是把多条命令打包成批依次执行，**中间不能根据前一条命令的返回值写 `if stock < qty` 条件分支**！
- **局限 2**：虽然可以配合乐观锁 `WATCH stockKey`，但在 5000 人同时抢 10 件爆品的热点秒杀场景下，只要有 1 个人改了 `stockKey`，其余 4999 个并发请求全部 `WATCH` 校验失败被迫疯狂重试，CPU 和网络瞬间打满雪崩！

#### 3.2.3 终极正解：Redis 单线程 + Lua 脚本四合一原子执行

回忆 [04a — Redis 核心原理](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md)：**Redis 执行命令的核心工作线程是单线程的**。当你把一段 **Lua 脚本（嵌入在 Redis 内部的轻量脚本引擎）** 发送给 Redis 执行时，Redis 会把整段脚本视为**一条不可分割的超级命令**——在它跑完之前，绝对不会插入任何其他客户端的任何命令！

一次网络往返（1 RTT），我们在 Redis 单线程内部原子完成 **4 件事**：
1. 校验购买数量合法；
2. 检查用户是否已在已购集合中（**一人一单防连点**）；
3. 读取库存并判断是否充足；
4. `DECRBY` 扣减库存 + `SADD` 记录已购用户！

**更贴心的性能优化——`EVALSHA` 自动缓存机制**：  
如果每次秒杀都把几百字节的 Lua 源码发给 Redis，网络带宽浪费很大。使用 `go-redis/v9` 提供的 **`redis.NewScript(src)`** 时，客户端会：
1. 在本地算出脚本源码的 40 字节 SHA1 哈希值；
2. 每次请求只发送极短的 `EVALSHA <sha1> 2 key1 key2 arg1 arg2`；
3. 如果 Redis 重启过、内存里还没有这份脚本（返回 `NOSCRIPT` 错误），`go-redis` 会自动静默降级发一次完整 `EVAL` 把脚本缓存到 Redis 内存里，后续请求继续走极速 `EVALSHA`！

#### 3.2.4 完整可运行代码剖析（摘自 `lab02/internal/seckill/lua_seckill.go`）

```go
// KEYS[1]: 库存 Key，例如 "seckill:stock:SKU-1001"
// KEYS[2]: 已抢购用户集合 Key，例如 "seckill:buyers:SKU-1001"
// ARGV[1]: userID
// ARGV[2]: quantity（正整数）
var seckillDeductScript = redis.NewScript(`
local stockKey = KEYS[1]
local buyersKey = KEYS[2]
local userID = ARGV[1]
local qty = tonumber(ARGV[2])

if (not qty) or (qty <= 0) then
    return -4
end

-- 1. 一人一单防重检查（杜绝前端并发连点或脚本刷单绕过）
if redis.call("SISMEMBER", buyersKey, userID) == 1 then
    return -3
end

-- 2. 读取当前库存
local current = redis.call("GET", stockKey)
if not current then
    return -1
end

-- 3. 库存充足性校验
if tonumber(current) < qty then
    return -2
end

-- 4. 原子扣减库存 + 记录已购用户（单线程不可打断，零超卖！）
redis.call("DECRBY", stockKey, qty)
redis.call("SADD", buyersKey, userID)
return 1
`)
```

> **深度追问：如果 Redis Lua 预扣成功了，但下一步写 PostgreSQL 订单表失败（比如 DB 闪断）怎么办？**  
> 这就必须准备**幂等逆向回补脚本**（见 `lab02/internal/seckill/lua_seckill.go` 中的 `seckillRollbackScript`）：
> ```lua
> -- 仅当 userID 确实在已购集合中时才移除并加回库存！
> -- 即使因为网络超时被重试调用 2 次，库存也绝不会多加！
> if redis.call("SREM", KEYS[2], ARGV[1]) == 1 then
>     redis.call("INCRBY", KEYS[1], tonumber(ARGV[2]))
>     return 1
> end
> return 0
> ```
> **极致极端情况兜底**：万一连执行回补的那一瞬间 Go 进程也突然断电宕机了，导致 Redis 多扣了 1 个名额（少卖 1 件，注意绝不会超卖！），生产系统还会配一个**分钟级异步对账任务（Reconciliation Job）**，比对 PostgreSQL 有效订单数与 Redis 库存差额，自动平滑校准。

---

### 3.3 分布式锁（Distributed Lock）的 4 大经典生产陷阱

什么时候需要**分布式锁（Distributed Lock）**？  
当你部署了 3 台 Go 服务容器（Pod A / Pod B / Pod C），它们同时可能触发“**给同一个用户结算月账单**”或“**防止定时任务在 3 台机器上同时跑 3 遍**”时，单机内存里的 `sync.Mutex` 只能拦住同一进程内的 Goroutine，**根本拦不住另一台容器里的进程**。你需要一把放在所有容器都能看到的公共区域（如 Redis）里的锁。

**但是，90% 初学者手写 Redis 分布式锁都会连续掉进 4 个深坑！** 让我们逐层排雷：

#### 陷阱 1：先 `SETNX` 再 `EXPIRE` → 永久死锁！
- **❌ 灾难写法**：先发 `SETNX lock:job 1`，成功后再发 `EXPIRE lock:job 30`。如果第一条刚成功，Go 进程就 OOM 崩溃了，`EXPIRE` 永远没机会执行，这把锁就**永久霸占不释放**，系统彻底卡死！
- **✅ 正解**：使用 Redis 单条原子命令 **`SET key token NX PX 30000`**（在 `go-redis` 中 `rdb.SetNX(ctx, key, token, ttl)` 底层已自动发送原子带 TTL 的 `SET ... NX PX` 命令）。

#### 陷阱 2：业务超时锁过期 → `DEL` 误删别人的锁（最隐蔽的线上事故！）

盯紧下面这张时序图——这是面试与生产排障的头号常客：

```mermaid
sequenceDiagram
    participant A as Worker A
    participant R as Redis 锁 (TTL=5s)
    participant B as Worker B

    A->>R: 1. SET lock token-A NX PX 5000 (抢锁成功)
    Note over A: 2. 遇到 GC 停顿或慢 SQL，耗时 7s！
    Note over R: 3. 第 5s 时锁自动过期消失！
    B->>R: 4. 第 6s：SET lock token-B NX PX 5000 (合法抢锁成功！)
    A->>R: 5. 第 7s：A 醒来执行完毕，直接调用 DEL lock！
    Note over R,B: 💥 灾难：A 把 B 正在使用的锁给删了！Worker C 立刻抢锁与 B 同时修改数据！
```

- **✅ 唯一正解（唯一 Token + Lua 原子比对解锁）**：
  1. 抢锁时，Value 绝不能写死成 `"1"`，必须写入**每个请求独一无二的随机字符串 `token`（如 128-bit 随机 Hex/UUID）**；
  2. 解锁时，绝不能直接 `DEL`，必须执行 **Lua 脚本先 `GET` 核对 `token` 是自己的再 `DEL`**（而且不能在 Go 里先 `GET` 再 `DEL`，否则两步之间依然有竞态窗！）：
  ```lua
  if redis.call("GET", KEYS[1]) == ARGV[1] then
      return redis.call("DEL", KEYS[1])
  end
  return 0
  ```

#### 陷阱 3：业务就是可能跑超过 TTL 怎么办？→ Watchdog（看门狗）自动续期

如果业务正常耗时 2 秒，偶尔遇上大查询要跑 8 秒，你把锁 TTL 设成 60 秒（进程真挂了别人要傻等 1 分钟）太慢，设成 5 秒又容易提前过期。
- **✅ 工业级解法（Watchdog 看门狗，Java Redisson 经典思路的 Go 实现）**：
  - 加锁时设一个适中的短 TTL（比如 `10s`），同时启动一个**绑定 `watchCtx` 的后台续期 Goroutine**，每隔 `TTL / 3`（约 `3.3s`）执行一次 Lua 脚本：`如果锁还是我的 token，就把过期时间重新拉回 10s`；
  - 如果 Go 进程还活着在认真干活，锁会一直续命直到任务结束 `Unlock()`；
  - 如果 Go 进程意外崩溃断电，看门狗协程随进程一起死亡，锁会在最多 `10s` 后自动过期释放，绝不死锁！
  - **Go 并发防泄漏红线**：`Unlock()` 必须先调用 `stopWatch()` 并等待 `<-watchDone` 确认看门狗 Goroutine 彻底退出，绝不能留野生协程空转！（完整生产实现见 `lab02/internal/seckill/distlock.go`）。

#### 陷阱 4：Redis 主从异步复制导致的“幽灵双锁”与 Fencing Token 兜底

即便你把上面 3 点做到 100 分，Redis 集群还有一个物理级软肋：
1. Worker A 在 Redis **主节点（Master）** 抢锁成功；
2. Redis 主从复制默认是**异步**的——还没来得及把这把锁同步给**从节点（Replica）**，主节点突然断电宕机；
3. 哨兵把从节点提升为新主节点——新主节点里**根本没有这把锁**！Worker B 立刻也在新主节点抢锁成功！此刻 A 和 B 同时认为自己持有锁！

> **资深架构师的清醒认知（关于 Redlock 与 Fencing Token）**：
> - 业界曾提出多实例多数派抢锁算法 **Redlock**，但分布式权威学者 Martin Kleppmann 指出：即便用了 Redlock，如果 Worker A 在抢锁后发生长时间进程冻结（GC STW 垃圾回收全局停顿 / OS 调度暂停）导致锁过期，它醒来后发出的写库数据包依然可能晚于 Worker B 到达数据库覆盖新数据！
> - **真正不可攻破的终极防线**：
>   1. **单调递增凭证（Fencing Token）**：如果底层存储支持校验版本号，锁服务每次发锁附带一个单调递增数字（如 `token=33` → `token=34`），存储层拒绝任何版本号小于当前已见最大值的写入；
>   2. **实战铁律**：**在互联网工程里，把 Redis 分布式锁定位为“提高效率、拦截 99.9% 并发冲突的门卫”，但对资金/库存/订单等性命攸关的数据正确性，最终必须由 PostgreSQL 的唯一索引（`UNIQUE`）、状态机条件更新（`WHERE status = 'PENDING'`）或乐观锁版本号（`WHERE version = $1`）来兜底！**

---

### 3.4 终极难题：Transactional Outbox（本地消息表）彻底解决 DB + MQ 双写不一致

还记得我们在 `01b` 结尾留下的那个终极悬念吗？  
在 `FlashFlow V2` 里，用户下单时需要做两件事：
1. 往 **PostgreSQL** 的 `orders` 表写入一条新订单；
2. 往 **Redpanda（MQ）** 的 `order.created` Topic 发送一条消息，通知下游异步核销库存、发优惠券、发通知。

#### 3.4.1 为什么“顺手在 Service 里既写 DB 又发 MQ”是两条死路？

不管你把哪一行放前面，都会在生产中炸出灾难性的**双写不一致（Dual-Write Inconsistency）**：

```mermaid
flowchart TD
    subgraph Dead1["❌ 死路 A：先提交 PG 事务，再发 Redpanda"]
        A1["1. PG COMMIT 订单成功 ✅"] --> A2["2. 准备发 Redpanda...<br/>💥 进程崩溃 或 Redpanda 闪断"]
        A2 --> A3["灾难结果：用户看到下单成功，<br/>但 MQ 永远没收到消息 → 永久丢单/不发货！"]
    end

    subgraph Dead2["❌ 死路 B：先发 Redpanda，再提交 PG 事务"]
        B1["1. Redpanda 发送成功 ✅"] --> B2["2. PG 事务因约束冲突/超时 ROLLBACK 💥"]
        B2 --> B3["灾难结果：订单根本不存在，<br/>下游却收到幽灵事件白白扣库存发货！"]
    end

    subgraph Dead3["❌ 死路 C：把发 MQ 塞进 PG 事务里面"]
        C1["BEGIN → INSERT order → 发 MQ(阻塞网络!) → COMMIT"] --> C2["灾难 1：MQ 慢 1 秒，PG 连接池锁死 1 秒！<br/>灾难 2：MQ 发完但最后 COMMIT 失败依然幽灵事件！"]
    end

    style A3 fill:#fce8e6,stroke:#d93025
    style B3 fill:#fce8e6,stroke:#d93025
    style C2 fill:#fce8e6,stroke:#d93025
```

#### 3.4.2 降维打击：Transactional Outbox（本地消息表）的精妙设计

怎么才能做到**既绝不丢消息、也绝不发幽灵事件、还不把 MQ 故障传导给用户下单接口**？  
架构大师们想出了一个极其优雅的招数——**借壳单库 ACID（Transactional Outbox Pattern）**：

> **生活类比**：你写完一封重要合同（`orders` 表），不想亲自跑去邮局（怕半路邮局关门耽误签下一份合同）。于是你在自己办公桌旁放一个**“发件箱（Outbox）”托盘**——每签完一份合同，顺手把要寄的信塞进自己桌上的托盘里（**同一个房间内原子动作，要么合同和信都放下，要么都不放**）。另有一位专职**邮差（Outbox Relay）**，每隔 100 毫秒来扫一眼托盘，把信送去邮局（Redpanda），邮局盖章确认收妥后，邮差就在托盘记录上勾掉“已寄出（`SENT`）”！即使邮局今天停电半小时，你签合同丝毫不受影响，邮局来电后邮差会自动把托盘里积压的信一封不落地补寄出去！

完整闭环架构图如下（这就是 `FlashFlow V2` 的核心脊椎！）：

```mermaid
sequenceDiagram
    participant User as Order API (Gin)
    participant PG as PostgreSQL (orders + outbox_events)
    participant Relay as Outbox Relay (后台中继进程)
    participant MQ as Redpanda (order.created)
    participant Cons as Order Consumer (幂等消费)

    Note over User,PG: ① 单库本地 ACID 事务（同生共死！）
    User->>PG: BEGIN; INSERT orders; INSERT outbox_events(status='PENDING'); COMMIT;
    PG-->>User: 毫秒级提交成功（即使 Redpanda 此刻宕机也完全不受影响！）

    Note over Relay,MQ: ② 异步可靠投递（At-least-once）
    loop 每 100ms 轮询（多实例支持 SKIP LOCKED）
        Relay->>PG: SELECT ... WHERE status='PENDING' FOR UPDATE SKIP LOCKED LIMIT 50
        PG-->>Relay: 返回待发事件批次
        Relay->>MQ: Produce(key=order_id, value=payload, AllISRAcks)
        MQ-->>Relay: ACK 确认落盘
        Relay->>PG: UPDATE outbox_events SET status='SENT', sent_at=NOW()
    end

    Note over MQ,Cons: ③ 消费端幂等兜底（衔接 01b！）
    MQ-->>Cons: 拉取消息（即使 Relay 改 SENT 前崩溃导致重发 1 次）
    Cons->>Cons: 查 consumed_events 唯一索引幂等去重 → 精确一次业务效果！
```

#### 3.4.3 核心 SQL 细节：为什么生产轮询必须加 `FOR UPDATE SKIP LOCKED`？

假设 `Outbox Relay` 为了高可用部署了 **2 个副本**（`relay-1` 和 `relay-2`）。如果直接写普通 `SELECT * FROM outbox_events WHERE status = 'PENDING' LIMIT 50`，两个 Relay 会同时捞到完全一样的 50 条事件并全发两遍！

PostgreSQL 提供了一个专为队列轮询而生的神级子句——**`FOR UPDATE SKIP LOCKED`**：

```sql
-- 生产级 Outbox 轮询抢占 SQL（PostgreSQL 16 原生支持，配合联合部分索引极速命中）
-- 推荐索引：CREATE INDEX idx_outbox_pending ON outbox_events (next_retry_at, id) WHERE status = 'PENDING';
SELECT id, aggregate_id, topic, payload, retry_count
FROM outbox_events
WHERE status = 'PENDING'
  AND next_retry_at <= NOW()
ORDER BY id ASC
LIMIT 50
FOR UPDATE SKIP LOCKED;
```

它的魔力在于：
- `relay-1` 抢到了 ID `1~50` 并加上行锁；
- 几乎同时到达的 `relay-2` 看到 `1~50` 已经被锁住了，**既不死等阻塞、也不重复抢夺**，而是直接**跳过（`SKIP LOCKED`）**，顺滑捞走 ID `51~100` 并行投递！
- **如果某条事件因 MQ 拒绝连续失败超过 `MaxRetries`**：将其状态置为 `DEAD` 并触发监控告警，彻底防止单条坏数据堵死后续正常订单。

#### 3.4.4 Outbox 中继两种实现路线对比：Polling 轮询 vs CDC（Debezium）

| 维度 | 定时轮询（Polling Publisher + `SKIP LOCKED`） | 变更数据捕获（CDC，如 Debezium 读 PG WAL 日志） |
| :--- | :--- | :--- |
| **工作原理** | 独立 Go 协程/进程每 `50~200ms` 轮询一次 `outbox_events` | 监听 PostgreSQL 底层逻辑复制日志（WAL），实时把 `INSERT` 转为 Kafka 消息 |
| **投递延迟** | `50ms ~ 200ms`（绝大多数电商/订单业务绰绰有余） | 亚毫秒 ~ 十毫秒级 |
| **运维复杂度** | **极低**（纯 Go 代码 + 一张表，零新增中间件，排障直观） | **高**（需运维 Kafka Connect 集群、开启 PG `wal_level=logical` 并监控 Replication Slot 复制槽进度，一旦消费端挂掉忘清理会撑爆主库磁盘） |
| **适用阶段** | **中小团队、中大型核心业务、本课程 `FlashFlow V2` 首选** | 超高写入 QPS（数万 TPS+）且已有专职数据基础设施团队 |

---

### 3.5 最终一致性与 Saga 补偿思维

学完 Redis Lua 和 Outbox，让我们站到架构师高度看清整条跨服务链路：

假设一笔复杂业务跨越 3 个独立微服务：
- `T1`：订单服务创建订单（状态 `PENDING`）
- `T2`：库存服务扣减商品库存
- `T3`：支付服务扣减用户余额

如果 `T1` 成功、`T2` 成功，但到了 `T3` 发现**用户银行卡余额不足失败了**，怎么办？前面两个服务的本地事务早就 `COMMIT` 了，不可能执行数据库 `ROLLBACK`！

这就引出了分布式长事务的标准模式——**Saga 模式（长活事务拆分 + 逆向补偿）**：  
为每一个正向动作 `Ti`，提前设计好一个**业务级的逆向补偿动作 `Ci`（Compensating Action）**——当第 `k` 步失败时，按相反顺序依次执行 `C(k-1) → ... → C1`，把系统恢复到业务语义上的一致态！

```mermaid
flowchart LR
    T1["T1: 创建订单<br/>(PENDING)"] --> T2["T2: 扣减库存"]
    T2 --> T3["T3: 扣减余额"]
    T3 -- "成功 ✅" --> Done["订单流转 PAID"]
    T3 -- "余额不足失败 ❌" --> C2["C2 补偿: 回补库存"]
    C2 --> C1["C1 补偿: 关闭订单<br/>(CANCELLED)"]

    style T3 fill:#fef7e0,stroke:#f9ab00
    style C2 fill:#fce8e6,stroke:#d93025
    style C1 fill:#fce8e6,stroke:#d93025
```

Saga 有两种经典落地风格：
1. **协同式（Choreography，事件接力）**：没有总指挥，靠 MQ 事件触发下一跳（订单发 `order.created` → 库存消费后发 `stock.reserved` → 支付失败发 `payment.failed` → 库存和订单各自监听并补偿）。**适合 2~3 步的简单链路（如 `FlashFlow V2`）**；超过 4 个服务后事件网状满天飞极难维护。
2. **编排式（Orchestration，中心状态机）**：引入一个专门的协调器（或工作流引擎如 Temporal / 状态机表），由中心依次调用各服务并记录持久化步骤状态，出错时由中心统一调度逆向补偿。**适合 4 步以上的复杂业务或 Stage 4 的 AI Agent 多步工作流**！

> **生产级 Saga 补偿必须守住的三条铁律（缺一不可）**：
> 1. **补偿必须幂等（Idempotent）**：网络超时导致 `C2(回补库存)` 被调用两次，库存只能加回一次（参考 3.2.4 的 `seckillRollbackScript`）；
> 2. **允许空补偿（Empty Compensation）**：如果 `T2` 的请求堵在半路还没到达库存服务，上游就超时发起了 `C2` 补偿——库存服务发现查无此扣减记录，也必须返回“补偿成功”并记下一条已取消标记，不能一直报错卡死补偿流；
> 3. **防悬挂（Anti-Suspension）**：接上条，当晚到的 `T2` 幽灵请求 3 秒后终于到达库存服务时，必须先查一下“这笔订单是不是已经被空补偿/取消了”，若是则直接拒绝执行 `T2`，防止扣完库存再也没人来还！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：在 Lua 脚本源码里直接拼接变量字符串 → 打爆 Redis 内存！
- **❌ 错误写法**：
  ```go
  // 灾难！每次传入不同的 userID 都会拼出一段全新源码，Redis 会缓存成百上千万份脚本直至 OOM！
  script := fmt.Sprintf(`if redis.call("SISMEMBER", "buyers", "%s") == 1 then return -3 end ...`, userID)
  rdb.Eval(ctx, script, []string{"stock"})
  ```
- **✅ 正确写法**：
  ```go
  // 脚本源码固定为包级常量（redis.NewScript），所有动态参数一律通过 KEYS 和 ARGV 传入！
  res, err := seckillDeductScript.Run(ctx, rdb, []string{stockKey, buyersKey}, userID, qty).Int64()
  ```

### 坑 2：分布式锁解锁时不核对 Token，直接 `rdb.Del(ctx, key)`
- **❌ 错误写法**：
  ```go
  // 一旦本协程业务超时锁已过期，这一行 DEL 会精准误删另一个正在干活的协程刚抢到的锁！
  defer rdb.Del(context.Background(), lockKey)
  ```
- **✅ 正确写法**：
  ```go
  // 始终用“随机唯一 Token + Lua 原子比对 DEL”解锁，并用带合理短超时的独立 ctx 防止外层 ctx 取消导致解锁跳过
  unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
  defer cancel()
  _ = lock.Unlock(unlockCtx)
  ```

### 坑 3：把发 Redpanda 的代码写进 PostgreSQL 事务 `tx` 内部
- **❌ 错误写法**：
  ```go
  tx, _ := pool.Begin(ctx)
  _, _ = tx.Exec(ctx, "INSERT INTO orders ...")
  // ❌ 致命双坑：① 把网络 I/O（发 MQ）塞进数据库事务，MQ 抖动 1 秒全站 DB 连接池立刻雪崩；
  //             ② 即使 MQ 发送成功，下一行 tx.Commit() 依然可能因冲突/断连失败，造成幽灵事件！
  _ = kafkaClient.ProduceSync(ctx, record)
  _ = tx.Commit(ctx)
  ```
- **✅ 正确写法**：
  ```go
  // 本地事务只写 DB 自身的两张表（微秒/毫秒级释放行锁与连接），投递 MQ 全部交给独立 Outbox Relay！
  tx, _ := pool.Begin(ctx)
  defer tx.Rollback(ctx)
  _, err = tx.Exec(ctx, "INSERT INTO orders ...")
  _, err = tx.Exec(ctx, "INSERT INTO outbox_events (aggregate_id, topic, payload, status) VALUES ($1, $2, $3, 'PENDING')", ...)
  err = tx.Commit(ctx)
  ```

### 坑 4：Outbox 表只写不清理 + 多 Relay 轮询忘加 `SKIP LOCKED`
- **❌ 错误写法**：`SELECT * FROM outbox_events WHERE status = 'PENDING' LIMIT 100`（不加锁、不建部分索引、已发送的历史行永远不归档清理）。几个月后 `outbox_events` 膨胀到几千万行，每 100ms 一次的轮询直接把 PostgreSQL CPU 干到 100%！
- **✅ 正确写法**：
  1. 轮询 SQL 必须带 `FOR UPDATE SKIP LOCKED`；
  2. 为待发状态建**部分索引（Partial Index）**：`CREATE INDEX idx_outbox_pending ON outbox_events (next_retry_at, id) WHERE status = 'PENDING';`（只索引几十条待发行，表再大查询也永远 `< 1ms`！）；
  3. 定期归档或批量清理 7 天前已 `SENT` 的历史记录（或按天分区直接 `DROP TABLE` 零碎片清理）。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：一致性手段选型对照表

| 一致性方案 | 适用场景 | 性能 / 延迟 | 代价与边界 |
| :--- | :--- | :--- | :--- |
| **单库 PG 事务 + 行锁/乐观锁** | 并发温和（几百 TPS 内）、数据全在同库（如后台管理、低频核心账务） | 中 | 热点单行极易锁竞争打满连接池 |
| **Redis + Lua 原子预扣** | 高并发写热点（秒杀库存、抢红包、一人一单限购） | **极高（万~十万 QPS）** | 仅存内存状态，需配合下游异步落库、失败回补与定时对账 |
| **Redis 分布式锁（Token+Watchdog）** | 多副本防重执行（定时任务防重、防并发重复建单提效） | 高 | 主从切换有极端丢锁可能，**不能替代 DB 唯一约束做终极一致性兜底** |
| **Transactional Outbox + 消费幂等** | DB 写完必须可靠发 MQ 事件（订单、支付结果通知、审计） | 高（写库零额外网络耗时） | 引入几十~百毫秒异步延迟，消费者必须实现幂等去重 |
| **Saga 编排/协同补偿** | 跨 3 个以上微服务/外部支付渠道的长流程业务 | 中 | 业务代码需额外编写并维护幂等补偿、空补偿与防悬挂逻辑 |

### 5.2 AI 生成代码审查哨兵

> 如果你让 AI（Copilot / Cursor / ChatGPT）帮你生成 Redis 秒杀、分布式锁或 Outbox 的 Go 代码，Review 时必须死盯下面 **4 条红线**：
> 1. **分布式锁写死 Value 或直接 `DEL`（最常见！）**：AI 极喜欢生成 `rdb.SetNX(ctx, key, "1", 10*time.Second)` + `defer rdb.Del(ctx, key)`。**排查关键词**：检查解锁是否使用 `redis.NewScript` 比对随机 `token`！
> 2. **Watchdog 看门狗协程泄漏**：让 AI 加锁续期时，它经常 `go func() { for range time.Tick(...) { ... } }()`，既不用 `time.NewTicker` 也不在 `Unlock` 里 `cancel()`，跑一天泄漏几万个 Goroutine。**排查关键词**：检查 `stopWatch()` 与 `defer ticker.Stop()`。
> 3. **Lua 脚本里执行循环或重逻辑 / 拼接字符串**：Redis 单线程执行 Lua，若 AI 在脚本里写了 `KEYS *` 扫描或循环几千次，整个 Redis 会瞬间卡死阻塞全站！**排查关键词**：Lua 脚本必须 `O(1)` 复杂度、参数全走 `KEYS/ARGV`。
> 4. **Outbox 轮询缺少指数退避与 `DEAD` 状态封顶**：AI 写的简单 Relay 往往每 100ms 无脑狂捞失败事件，一旦遇到一条格式异常或下游拒绝的事件，会在 1 分钟内把数据库日志和告警群刷爆！**排查关键词**：检查 `next_retry_at` 指数退避与 `retry_count >= maxRetries` 转 `DEAD`。

---

## 6. 动手实验（Hands-on）

现在立刻打开配套工程 **[`labs/lab02-outbox-and-grpc/`](./labs/lab02-outbox-and-grpc/README.md)**，依次跑通本篇对应的 **3 组实战验证**（Windows PowerShell）：

```powershell
# 1. 进入实验目录，跑通全部离线并发测试与 -race 竞态检查（亲眼见证非原子超卖 vs Lua 零超卖 vs Outbox 多实例 SKIP LOCKED）
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
go vet ./...
go test -race -v ./internal/seckill/... ./internal/outbox/...

# 2. 零依赖直观演示：DB 事务回滚零幽灵事件 + Redpanda 断网期间下单不丢单、恢复后自动追平
go run ./cmd/outbox-demo

# 3. （需已启动 infra/ 的 --profile core）连接本机真实 Docker Redis 7 实机复现超卖、Lua 防超卖与 Watchdog 续期
go run ./cmd/redis-demo -redis localhost:6379
```

**验收标准**：
- `go test -race` 全部 `PASS`，你能亲眼看到 `TestNaiveDeductCausesOverselling` 扣成负数，而 `TestAtomicLuaSeckillZeroOversellAndOnePerUser` 在 300 并发下精确卖出 20 件、剩余 `0`；
- `outbox-demo` 在断网模拟期 4 笔下单全部落库 `PENDING`，恢复后自动全部流转为 `SENT`；
- `redis-demo` 在真实 Docker Redis 上复现同样结果，且 Worker A 过期迟到解锁被精准拦截返回 `ErrLockNotOwned`。

---

## 7. 思考题与自测（Check Your Understanding）

1. **Redis Lua 与数据库对账题**：在秒杀架构中，请求先通过 Redis Lua 预扣成功，接着在写 PostgreSQL 订单 + Outbox 事务时，PostgreSQL 突然返回 `connection refused`（短暂故障）。代码进入错误处理分支调用 `RollbackAtomic` 回补 Redis，结果很不巧**回补 Redis 前这一毫秒 Go 进程也崩溃了**！请问：此时系统会出现“超卖”还是“少卖”？生产系统应该如何自动兜底修复这种极端情况？
2. **Outbox 重复投递边界题**：假设 `Outbox Relay` 从 PostgreSQL 捞到事件 `#101`，成功投递给了 Redpanda 并收到了 ACK；但就在下一行准备执行 `UPDATE outbox_events SET status = 'SENT' WHERE id = 101` 的前 1 毫秒，Relay 进程被 K8s 杀掉了！请问接下来会发生什么？这套架构是不是有 Bug？
3. **分布式锁选型题**：同事为了防止用户“手抖连点 2 次下单按钮导致生成 2 笔重复订单”，只加了一把 3 秒 TTL 的 Redis 分布式锁（Key 为 `lock:create_order:{user_id}:{sku_id}`），没有在 PostgreSQL `orders` 表加唯一索引。你作为架构师做 Code Review 时，能举出至少 **2 种** 依然会产生重复订单的线上场景吗？应该怎么改？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **Redis 预扣成功但 PG 失败且未回补参考思路**：
   - **结果是“少卖（库存泄漏 1 件）”，绝不是“超卖”**！因为 Redis 名额已经扣掉 1 个，但实际订单并没有生成——在商业风险上，短暂少卖 1 件（且可事后释放）远比超卖 100 件引发法律赔付安全得多。
   - **自动兜底方案**：
     1. 常规情况靠捕获 PG 错误后立即同步调用幂等 `RollbackAtomic` 回补（覆盖 99.99%）；
     2. 极端进程崩溃情况，靠**定时对账/延迟扫描任务**：每分钟扫描 `buyers` 集合中超过 N 分钟却在 PostgreSQL `orders` 表查无对应记录的 `userID`（或用 Redis ZSET 记录预扣时间戳），确认无单后调用同一个幂等 `RollbackAtomic` 自动释放库存回池！
2. **Relay 发完 MQ 但来不及更新 `SENT` 就崩溃参考思路**：
   - **会发生什么**：几秒后该行锁/租约释放，另一个 Relay 实例重新捞到仍处于 `PENDING` 的事件 `#101`，并再次发送到 Redpanda——也就是说，**Outbox Relay 提供的投递语义严格来说是 `At-least-once`（至少一次），而非 `Exactly-once`！**
   - **这不是 Bug，而是分布式系统的必然设计**：因为 Relay 与 `01b` 中讲的 **消费者幂等去重（`consumed_events` 唯一索引）** 构成了天作之合！重复发往 Redpanda 的那条 `#101` 带着相同的 `event_id`，下游消费者查去重表直接安全忽略，整个端到端链路依然保持**业务级精确一次（Effectively-once）**！
3. **仅靠 3 秒 Redis 锁防重复下单的 2 种击穿场景参考思路**：
   - **场景 1（慢请求超 TTL）**：第一次下单请求遇到 PG 慢查询或网络抖动耗时 4 秒，第 3 秒时 Redis 锁自动过期；用户第 3.5 秒点第二次直接抢锁成功，两笔重复订单全部落库！
   - **场景 2（用户过 4 秒再点 / Redis 主从故障切换）**：第一次下单其实已经成功，但响应包在弱网下丢了，用户 4 秒后重试同一份表单，3 秒锁早就没了，瞬间生成第二笔单（或者 Redis 主节点重启锁丢失，瞬间击穿）。
   - **正确架构改法**：前端/网关为每次下单意图生成全局唯一 **`idempotency_key`（幂等键）**，在 PostgreSQL `orders` 表对 `idempotency_key`（或秒杀场景的 `(user_id, activity_id, sku_id)`）建立**数据库唯一索引（`UNIQUE INDEX`）**！Redis 分布式锁/Lua 负责挡在前面拦截 99.9% 并发流量保护 DB，**PostgreSQL 唯一索引作为终极原子底线，100% 杜绝重复下单**！

</details>

---

> **下一站预告**：现在我们已经用 Redis Lua + Outbox 彻底解决了订单和消息的一致性难题。接下来，在 `FlashFlow V2` 中，订单消费者异步履约时，需要跨进程调用拆出去的独立库存微服务 **`inventory-rpc`（`:9091`）**——什么时候该拆微服务？为什么服务间通信选 **gRPC + Protobuf** 而不是 HTTP/JSON？如果上游已经超时了，怎么避免下游还在傻傻跑慢 SQL？  
> 请继续阅读 **[03 — 微服务拆分边界、Protobuf 演化与 gRPC 生产实战](./03-grpc-and-service-boundaries.md)**！
