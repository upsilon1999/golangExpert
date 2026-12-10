# FlashFlow V2 分布式高并发架构深度导读

> **所属项目**：`projects/02-flashflow/v2-distributed`  
> **前置阅读**：
> - [`./v1-architecture.md`](./v1-architecture.md)（V1 模块化单体架构）
> - [`./v1-loadtest-postmortem.md`](./v1-loadtest-postmortem.md)（V1 压测打爆与行锁瓶颈铁证）
> - [`../../../docs/03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md`](../../../docs/03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) & [`01b`](../../../docs/03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md)
> - [`../../../docs/03-distributed-arch/02-distributed-consistency-and-locks.md`](../../../docs/03-distributed-arch/02-distributed-consistency-and-locks.md) & [`03-grpc-and-service-boundaries.md`](../../../docs/03-distributed-arch/03-grpc-and-service-boundaries.md)
> - [`../../../docs/03-distributed-arch/04a-resilience-patterns.md`](../../../docs/03-distributed-arch/04a-resilience-patterns.md) & [`04b-observability-and-troubleshooting-sop.md`](../../../docs/03-distributed-arch/04b-observability-and-troubleshooting-sop.md)

---

## 1. 学习目标（Learning Objectives）

读完本文并亲手运行 `v2-distributed` 四服务后，你将能够：
1. **画清四进程协作边界**：说清 `order-api`、`outbox-relay`、`order-consumer`、`inventory-rpc` 各自拥有哪张表、承担什么职责，以及为什么每一步都精准解决 V1 的实测痛点。
2. **彻底掌握四层防超卖与防丢单闭环**：独立推导 Redis Lua 原子预扣、PG 失败补偿回滚、Transactional Outbox `SKIP LOCKED`、Redpanda 手动 Commit、Consumer `consumed_events` 与 Inventory `inventory_deductions` 双重幂等防线。
3. **打通跨异步队列的分布式链路追踪**：理解 W3C `traceparent` 如何穿过 **HTTP Header → PostgreSQL Outbox 列 → Redpanda Kafka Header → gRPC Metadata**，在 Jaeger 中拼出跨越 4 个进程的完整单一 `trace_id` 瀑布图。
4. **精准审计 AI 生成的分布式 Go 代码**：第一时间识破“先写库再发 MQ 双写”“回滚 Lua 没判重导致库存膨胀”“Kafka 开启 AutoCommit”“把业务库存不足当 gRPC 故障触发熔断”四大隐蔽线上杀手。

---

## 2. 前端/Node/Python 工程师心智对照（Mental Model Bridge）

如果你过去主要写前端或单机 Express/FastAPI 后端，初次看到 4 个独立 Go 进程可能会疑惑：“不就是下个单吗？为什么拆得这么细？”用下面这张对照表建立直觉：

| 你在前端 / 单体后端中的直觉 | FlashFlow V2 分布式高并发设计 | 为什么必须这么转换？ |
| :--- | :--- | :--- |
| 前端点“抢购” → 等后端把库存扣完、订单建好、短信发完，直接返回 `201 Created` | **同步受理 + 异步履约（`202 Accepted`）**：API 只做“资格抢占（Redis Lua）+ 留凭证（Order+Outbox）”，几十毫秒内返回“排队确认中”，后台平滑核销 | 磁盘数据库同一行库存锁的物理极限只有几十到几百 TPS；让 HTTP 干等行锁必然打满连接池并连坐雪崩 |
| 类似前端防抖（Debounce）合并重复点击 | **`singleflight`（读击穿合并）+ 三重幂等键（写防重）** | 缓存失效瞬间 60 个读并发只放 1 个查 DB；分布式网络重试是常态，“接口可安全重放”是硬底线 |
| `try { saveDB(); sendMQ(); }` 以为只要加了 `try/catch` 就不会丢数据 | **Transactional Outbox（本地消息表）** | 进程可能在 `saveDB()` 提交后、`sendMQ()` 执行前被断电或 **OOMKill（内存超限被操作系统强制杀死）**，任何内存 `catch` 都救不了已死的进程 |
| 服务间互调统一发 `fetch('http://.../api')` | **独立 `inventory-rpc`（gRPC + Protobuf `:9091`）** | 内网高频服务间调用需要编译期强类型契约、HTTP/2 多路复用以及原生 Context Deadline 级联取消 |
| 排障靠在控制台 `console.log` 搜索 | **单一 `trace_id` 贯穿 4 进程（Jaeger）+ Prometheus/Grafana 指标** | 订单经过 4 个异步进程后早已脱离原 HTTP 线程，只有把 W3C `traceparent` 显式接力透传才能还原现场 |

---

## 3. 系统全景架构与核心时序深度剖析

### 3.1 四服务边界与数据所有权全景图

```mermaid
flowchart TD
    Client["GoPulse / 客户端"] --> API["1. order-api (:8082)<br/>Gin + TokenBucket限流 + OTel + Prometheus"]

    subgraph ReadPath["读热点防线（消除 V1 缓存击穿）"]
        API -- "GET /products/:id" --> Cache["Redis Cache-Aside + Null Cache"]
        Cache -- "Miss 时同 Key 合并" --> SF["singleflight.Group<br/>60并发只放1个回源"]
        SF --> PGRead[("PostgreSQL<br/>products + inventory")]
    end

    subgraph WritePath["写热点异步削峰主链路（0超卖 + 0丢单）"]
        API -- "POST /orders/seckill" --> RL["TokenBucket 限流 (超限 429)"]
        RL --> Lua[("Redis 7<br/>Lua 原子预扣 + 去重 Hash")]
        Lua -- "预扣成功" --> PGOrder[("PostgreSQL 16 (无库存行锁!)<br/>同事务 INSERT orders + outbox_events")]
        PGOrder -. "若 PG 事务失败" .-> Rollback["Redis Lua 幂等补偿回滚"]
        PGOrder --> Relay["2. outbox-relay<br/>FOR UPDATE SKIP LOCKED 批量扫描"]
        Relay -- "franz-go AllISRAcks + traceparent" --> MQ[("Redpanda (:19092)<br/>flashflow.order.created")]
        MQ --> Consumer["3. order-consumer<br/>手动 Commit + consumed_events 幂等<br/>+ CircuitBreaker + Backoff Retry"]
        Consumer -- "重试耗尽/毒丸消息" --> DLQ[("Redpanda DLQ<br/>flashflow.order.dlq")]
        Consumer -- "gRPC + Deadline + traceparent" --> Inv["4. inventory-rpc (:9091)<br/>权威库存服务"]
        Inv --> PGInv[("PostgreSQL 16<br/>inventory_deductions 幂等 + inventory 最终扣减")]
        Consumer -- "核销成功回写状态" --> PGOrder
    end
```

---

### 3.2 端到端全链路时序图（含 W3C `traceparent` 跨进程接力）

```mermaid
sequenceDiagram
    autonumber
    participant C as 客户端 / GoPulse
    participant API as order-api (:8082)
    participant RD as Redis 7 (Lua)
    participant PG as PostgreSQL 16
    participant RL as outbox-relay
    participant MQ as Redpanda (:19092)
    participant CS as order-consumer
    participant INV as inventory-rpc (:9091)

    C->>API: POST /api/v1/orders/seckill (X-Idempotency-Key)
    Note over API: 开启 Root Span (trace_id=T1), 令牌桶限流校验
    API->>RD: EVAL preDeductLua (HEXISTS判重 + DECRBY + HSET)
    RD-->>API: {code=1 预扣成功, remaining=49}
    API->>PG: BEGIN TX (不锁 inventory 表!)
    API->>PG: INSERT orders (status='pending_confirm')
    API->>PG: INSERT outbox_events (status='PENDING', trace_parent=T1)
    API->>PG: COMMIT
    API-->>C: 202 Accepted (order_no, status=pending_confirm, X-Trace-ID=T1)

    Note over RL: 异步解耦边界 1：本地消息表轮询
    RL->>PG: UPDATE outbox_events SET status='PROCESSING' (... FOR UPDATE SKIP LOCKED)
    Note over RL: ExtractTraceParent(T1) -> 启动 Producer Span
    RL->>MQ: ProduceSync(topic=order.created, header[traceparent]=T1)
    RL->>PG: UPDATE outbox_events SET status='SENT'

    Note over CS: 异步解耦边界 2：Kafka Consumer Group 手动提交
    MQ->>CS: PollFetches(record + header[traceparent]=T1)
    Note over CS: ExtractTraceParent(T1) -> 启动 Consumer Span
    CS->>PG: SELECT EXISTS FROM consumed_events WHERE event_id=?
    CS->>INV: gRPC DeductStock (metadata[traceparent]=T1, timeout=1.5s, 熔断+退避重试)
    Note over INV: ExtractGRPCMetadata(T1) -> 启动 gRPC Server Span
    INV->>PG: TX: INSERT inventory_deductions ON CONFLICT DO NOTHING + UPDATE inventory
    INV-->>CS: DeductStatus_SUCCEEDED (remaining=49)
    CS->>PG: TX: INSERT consumed_events + UPDATE orders SET status='confirmed'
    CS->>MQ: CommitRecords(offset) 严格手动提交位移!
```

---

### 3.3 四大核心难点源码级拆解

#### 难点 1：Redis Lua 原子预扣与“防库存膨胀”幂等补偿（`internal/cache/seckill_lua.go`）
- **为什么不能在 Go 里先 `redis.Get` 判断 `> 0` 再 `redis.DecrBy`？**
  因为两条 Redis 命令之间存在网络间隙，100 个并发 Goroutine 会同时读到 `stock = 1` 并同时扣减成 `-99`，立刻超卖！
- **Lua 脚本如何消除竞态？**
  Redis 主线程执行单条 Lua 脚本时具备**天然单线程原子性（不会被其他客户端命令插队）**。`preDeductLuaScript` 在单次 **RTT（Round-Trip Time，网络往返时延）** 内一口气完成：`HEXISTS` 幂等判重 → `GET` 判断是否预热 → `stock < qty` 拦截 → `DECRBY` 扣库存 → `HSET` 写入预扣凭证。
- **如果 Redis 预扣成功，但紧接着 PostgreSQL 写订单事务失败怎么办？**
  在 `OrderService.PlaceSeckill` 的 `txErr != nil` 分支中，立刻调用 `rollbackLuaScript` 回补库存。注意该回滚脚本**绝不是盲目执行 `INCRBY`**，而是先查 `HGET dedupKey idempKey`——只有确认凭证存在才 `HDEL + INCRBY`！这样即便回滚逻辑被重复触发两次，库存也绝不会被虚空多加回去。
- **冷启动防覆盖细节**：当 `preDeductLuaScript` 返回 `-1`（Redis Key 尚未初始化）时，`OrderService.preDeductWithWarmup` 通过 `singleflight` 合并并发回源读取 PG `available_stock`，并用 **`SET ... NX`** 写入 Redis，杜绝并发下旧快照覆盖最新扣减值。

#### 难点 2：无行锁本地事务 + `FOR UPDATE SKIP LOCKED` 崩溃自愈 Relay（`internal/outbox/relay.go`）
- **为什么 V2 的 `order-api` 在 80 并发下能跑出 4,200+ RPS 且零连接池打爆？**
  仔细对比 V1 和 V2 的 SQL：
  - V1 事务：`SELECT ... FROM inventory WHERE product_id = 1 FOR UPDATE`（全库争抢唯一 1 行排他锁）+ `UPDATE inventory` + `INSERT orders`。
  - V2 事务：**纯追加写入** `INSERT INTO orders` + `INSERT INTO outbox_events`！PostgreSQL 的 `INSERT` 不争抢任何旧行锁，15 条连接全速并发写入，单次事务耗时仅 ~1–2ms！
- **Relay 为什么不用长事务包裹 Kafka 发送？**
  很多初学者会写成 `BEGIN → SELECT FOR UPDATE → 发 Kafka（网络耗时可能 2 秒）→ UPDATE SENT → COMMIT`。这是严重的**长事务反模式**（会把数据库连接一直霸占到 Kafka 超时）。
  V2 在 `queries/outbox.sql` 中采用生产级两步状态机：
  1. 短事务 **CTE（Common Table Expression，SQL 公用表表达式，即 `WITH picked AS (...)` 临时结果集语法）** 用 `FOR UPDATE SKIP LOCKED` 瞬间把一批待发记录更新为 `PROCESSING` 并立即提交释放数据库锁；
  2. 锁外执行 `franz-go` 网络投递（配置 `AllISRAcks`——等待所有同步副本落盘确认，防止 Broker 宕机丢消息），成功后改 `SENT`，失败按 Full Jitter 指数退避回写 `PENDING`，超上限转 `DEAD`；
  3. 万一 Relay 在 `PROCESSING` 期间进程崩溃，CTE 的 `OR (status = 'PROCESSING' AND updated_at < NOW() - INTERVAL '30 seconds')` 会在 30 秒后自动捞回重发，实现**零人工干预的崩溃自愈**！

#### 难点 3：Redpanda 手动 Commit + 双重幂等 + 死信队列（`internal/consumer/processor.go` & `internal/inventoryrpc/server.go`）
- **为什么必须有两张不同的幂等表（`consumed_events` 与 `inventory_deductions`）？**
  因为这是两个不同服务的**独立信任边界（Trust Boundary）**：
  - `consumed_events(event_id)` 保护 `order-consumer`：防止 Redpanda 发生 Rebalance 或 Relay 重发同一条消息时重复执行履约逻辑；
  - `inventory_deductions(idempotency_key)` 保护 `inventory-rpc`：防止 `order-consumer` 调 `DeductStock` 遭遇网络超时后发起第 2 次重试时，库存服务已经执行过第 1 次扣减而误扣两次！
- **毒丸消息（Poison Pill）防线**：如果某条消息 JSON 损坏或调用 `inventory-rpc` 重试 3 次仍失败，`order-consumer` 会将其包装成 `DLQEnvelope`（含原始 Topic/Partition/Offset/错误原因/Payload）投递到 `flashflow.order.dlq`，**然后安全提交主队列 Offset**，防止一条坏消息把整个分区的上万笔正常订单永久卡死。

#### 难点 4：跨越 4 进程的 W3C `traceparent` 接力（`internal/telemetry/tracing.go`）
在同步 HTTP 微服务里，OTel 中间件就能自动串联 Trace；但在**异步 Outbox + Kafka** 架构下，消息在数据库和队列里躺了几十毫秒后才被另一个进程捞出，如果不手动接力，Jaeger 里会断成 3 条孤立的碎片 Trace！
V2 通过标准 W3C `traceparent`（格式 `00-<32位trace_id>-<16位span_id>-01`）完成了全链路无缝接力：
1. `order-api` HTTP 中间件生成根 Span → 写 `outbox_events.trace_parent`；
2. `outbox-relay` 读取该列 → `ExtractTraceParent` 还原父 Context → 创建 Producer Span → 注入 Redpanda Record Header `traceparent`；
3. `order-consumer` 消费 Record → 从 Header `ExtractTraceParent` 还原父 Context → 创建 Consumer Span → `ClientTracingInterceptor` 注入 gRPC Outgoing Metadata；
4. `inventory-rpc` `ServerTracingInterceptor` → 从 gRPC Incoming Metadata `ExtractGRPCMetadata` → 创建 Server Span 与 PG 核销子 Span！

---

## 4. 高发踩坑与反模式（Pitfalls & Anti-Patterns）

### 坑 1：把“库存不足”当成 gRPC 异常返回 `codes.Internal`，导致熔断器误跳闸！
- ❌ **错误写法**：`inventory-rpc` 发现库存不够时返回 `status.Error(codes.Internal, "no stock")` → `order-consumer` 以为库存服务挂了，疯狂退避重试 3 次，连续 5 笔卖光后触发 `CircuitBreaker` 跳闸 `Open`，把后面其他商品的正常订单全部熔断进死信队列！
- ✅ **正确写法**：区分**业务状态**与**系统故障**。库存不足、重复请求属于确定性业务结果，返回 `codes.OK` + 枚举 `DEDUCT_STATUS_INSUFFICIENT_STOCK`（不重试、不触发熔断）；只有网络超时/连接断开（`Unavailable` / `DeadlineExceeded`）才重试并计入熔断！

### 坑 2：Redis 预扣成功、PG 落库失败，却忘记回滚 Redis（或回滚未做幂等）
- ❌ **错误写法**：只管 `DECRBY` 不写补偿（导致每次 DB 抖动都永久“吞掉”库存、商品明明还有货却报卖光）；或者失败时直接 `INCRBY` 不核对去重 Hash（重试两次导致库存凭空多出 1 件引发超卖）。
- ✅ **正确写法**：参考 `internal/cache/seckill_lua.go` 的 `rollbackLuaScript`，基于 `dedupKey` 中的 `idempotencyKey` 做“先查后删再加”的原子幂等回补。

### 坑 3：`singleflight` 回调里直接复用第一个 HTTP 请求的 `ctx`
- ❌ **错误写法**：`s.sfGroup.Do(key, func() { return db.Query(ctx, ...) })`。如果发起首波回源的买家 A 在 5ms 后刷页面断开了连接，他的 `ctx` 被取消，会导致共享同一结果的另外 59 个买家集体报错 500！
- ✅ **正确写法**：在 `ProductService.GetByID` 中使用 `context.WithoutCancel(ctx)`（配合独立 DB 查询超时），确保首请求取消绝不连坐共享协程。

### 坑 4：忘记关 Kafka `AutoCommit`
- ❌ **错误写法**：`franz-go` 默认按时间间隔自动提交 Offset。Consumer 刚拉到 50 条消息还没调完 `inventory-rpc` 就被重启，Kafka 以为已经消费完，重启后直接跳过这 50 条消息，**50 笔订单永远卡死在 `pending_confirm`！**
- ✅ **正确写法**：显式配置 `kgo.DisableAutoCommit()`，仅在 `HandleRecord` 返回 `nil`（业务落盘成功或已安全转入 DLQ）后调用 `CommitRecords(ctx, rec)`。

---

## 5. 架构权衡与 AI 代码审查哨兵（Trade-offs & AI Review Alert）

### 5.1 架构权衡（No Silver Bullet）
- **V2 赢得了什么？**：在 30ms 重履约压测下，吞吐量飙升 **50 倍+**，P95 延迟从 **1.56s 降至 43ms**，`503` 错误归零，且彻底隔离了读接口与写热点的故障域。
- **V2 付出了什么代价？**
  1. **强一致变最终一致**：用户拿到 `202 Accepted` 时订单处于 `pending_confirm`，需等待 ~0.5s–4s（取决于积压长度）才收敛为 `confirmed`，前端 UI 需配合轮询/SSE 展示“排队确认中”。
  2. **运维与调试复杂度提升**：从 1 个进程 + 2 个中间件变为 4 个进程 + 8 个容器组件；必须配合 Outbox 定期归档、DLQ 告警巡检和 Redis-PG 库存周期对账脚本。

### 5.2 AI 时代代码审查哨兵（让 AI 写分布式秒杀时必盯三处！）
如果你让 AI 生成类似 V2 的分布式秒杀与 Outbox 代码，AI 最容易写出以下三类隐蔽 Bug，审查时必须逐行盯紧：
1. **盯紧 `outbox_events` 扫描 SQL**：AI 极易漏写 `FOR UPDATE SKIP LOCKED` 或把 `ProduceSync` 塞进 PG 事务内部，一上多实例就重复发消息或锁死连接池！
2. **盯紧 Redis Lua 与 PG 的失败边界**：AI 常把 `redis.Decr` 和 `db.Insert` 顺手写完，完全忽略“PG 提交失败如何回补 Redis”以及“Redis 重启后冷启动如何用 `SET NX` 预热而不覆盖并发扣减”。
3. **盯紧 `traceparent` 与 gRPC `Deadline`**：AI 生成异步 MQ 代码时 90% 会直接传 `context.Background()`，导致 Jaeger 链路在 Kafka 处断成两截，且调用 gRPC 忘加 `context.WithTimeout` 造成 Goroutine 永久挂起。

---

## 6. 动手实验（Hands-on Lab）

请完成以下两项故障注入实操，亲身验证 V2 架构的容错韧性：

1. **实验 A：模拟 `inventory-rpc` 短暂宕机，验证“入口零报错 + 恢复后零丢单”**
   - 启动全套 V2 服务（`.\scripts\start-v2.ps1`），手动停止 `inventory-rpc` 进程（`Get-Process inventory-rpc | Stop-Process -Force`）。
   - 向 `http://127.0.0.1:8082/api/v1/orders/seckill` 发送 5 笔秒杀请求 → 观察 `order-api` **依然全部毫秒级返回 `202 Accepted`**（完全不受库存服务宕机影响！）。
   - 打开 Redpanda Console (`http://localhost:8085`) 观察消息积压与重试日志；重新启动 `go run ./cmd/inventory-rpc`，观察新进请求恢复正常履约。
2. **实验 B：在 Jaeger (`http://localhost:16686`) 中追踪单一 `trace_id` 跨 4 进程火焰图**
   - 执行 `v2-distributed/README.md` 第 4 节的单笔秒杀命令，复制输出的 `TraceID` 到 Jaeger 搜索框，逐层点开 9 个 Span，记录每一层（Redis Lua、PG Outbox、Relay、Kafka Consumer、gRPC Server、PG Deduct）的耗时占比。

---

## 7. 思考题与自测清单（Check Your Understanding）

1. **极端故障对账题**：假设在 `OrderService.PlaceSeckill` 中，Redis Lua 预扣成功了，随后 PG 事务提交 `orders + outbox_events` 竟然成功了，但在 `tx.Commit` 网络回包时客户端超时，触发了 `compensateRedisStock` 把 Redis 库存加回去了——这会导致什么后果？生产环境该如何彻底防范？
2. **分区有序性题**：在 `order-api` 写入 `outbox_events` 时，我们把 `partition_key` 设为了 `product_id`（商品 ID），而不是 `order_no`。请思考：在 3 个 Partition 的 Redpanda Topic 下，按 `product_id` 分区 vs 按 `order_no` 分区对**热点单品消费并行度**有什么截然不同的影响？

<details>
<summary>点击展开：架构师参考分析思路</summary>

1. **极端 `Commit` 超时误回滚 Redis 的后果与终极防御**：
   - **后果**：Redis 库存比真实 PG 库存多出 1 件，可能多放行 1 个请求进入异步队列。
   - **为什么最终依然 0 超卖？** 因为 `FlashFlow V2` 践行了**纵深防御（Defense in Depth）**：最终权威账本在 `inventory-rpc` 的 PostgreSQL `WHERE available_stock >= $2` 条件更新！多放进来的那 1 笔请求会被 `inventory-rpc` 拒绝返回 `INSUFFICIENT_STOCK`，`order-consumer` 会将其订单状态安全置为 `cancelled`，**绝对守住物理零超卖底线**！
   - **进一步优化**：若发生 `context.DeadlineExceeded` 这种“不确定是否已提交”的错误，不立刻盲目回滚 Redis，而是先用独立短上下文回查一次 `GetOrderByIdempotencyKey`——确认数据库中真没有该订单才回滚 Redis！
2. **Partition Key 选型权衡（热点 SKU 并行度）**：
   - **按 `product_id` 分区**：同一个热点商品（如 `product_id = 1`）的所有消息都会哈希到 **3 个分区中的唯一 1 个分区**，因此在同一 Consumer Group 内最多只有 **1 个消费者实例**串行消费该商品订单。好处是天然避免多消费者并发争抢同一行 PG 库存锁；缺点是当模拟 `work_ms = 30` 时，单分区串行排空 100 笔订单需要约 `3~4s`（正如我们在基准测试 Exp 3B 中亲测的 `3.93s`！）。
   - **按 `order_no` 分区**：100 笔订单均匀散落到全部 3 个分区，配合 3 个 `order-consumer` 副本并行消费，排空速度立刻提升近 **3 倍**（但要注意每个订单仍需走 `inventory-rpc` 原子扣减，且同一订单状态机事件仍需以 `order_no` 保证单订单内部顺序）。这正是真实架构设计中典型的 **“单品顺序性 vs 分区并行度”Trade-off**！

</details>
