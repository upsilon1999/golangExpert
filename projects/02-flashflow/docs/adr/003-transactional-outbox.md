# ADR-003：为什么引入 Transactional Outbox（本地消息表），而不是在 Service 里直接发 Kafka/Redpanda？

- **状态**：已采纳（Accepted）
- **所属项目**：`02-flashflow`（V2 分布式演进版）
- **关联阶段**：`Stage 3A`（分布式一致性与消息队列）

---

## 1. 背景与约束（Context）

在 `FlashFlow V1` 的压测诊断中（详见 [`../v1-loadtest-postmortem.md`](../v1-loadtest-postmortem.md)），我们用 `GoPulse` 证实了同步写入 PostgreSQL 库存行锁（`SELECT ... FOR UPDATE`）的物理上限：当事务内包含 30ms 业务耗时、80 并发冲击同一热点商品时，吞吐暴跌至 `84 RPS`、P95 飙升至 `1.52s`，并出现 84 次 `503 DB_OVERLOADED`。

在 V2 演进中，我们引入 **Redis Lua 原子预扣 + Redpanda (Kafka) 异步削峰**：`order-api` 快速落盘订单并发送 `OrderCreatedEvent` 到 Redpanda，后台 `order-consumer` 异步消费后通过 gRPC 核销 PostgreSQL 最终库存。

但这里立刻出现了一个经典且致命的分布式一致性难题——**数据库写入与发送 MQ 的“双写一致性（Dual-Write Consistency）”问题**：

如果我们在 `OrderService.PlaceSeckill` 中直接写两步：
```go
// ❌ 反模式：应用层直接双写 PG + Redpanda
err := createOrderInPG(ctx, order)        // 步骤 1：PostgreSQL 本地事务提交
err = publishToRedpanda(ctx, orderEvent)  // 步骤 2：网络发送 Redpanda
```
无论是**先写 DB 再发 MQ**，还是**先发 MQ 再写 DB**，只要进程崩溃、网络超时或 Redpanda 瞬断，都会制造难以挽回的线上事故：
- **先写 DB 后发 MQ**：步骤 1 提交成功、步骤 2 发出前进程被 OOMKill 或网络闪断 → 数据库里出现一笔永远卡在 `pending_confirm` 的“僵尸订单”，Redis 已被预扣、PostgreSQL 库存却永远不会被核销，**静默丢单！**
- **先发 MQ 后写 DB**：步骤 1 发出去了，步骤 2 写 DB 失败回滚 → 消费者收到一个数据库里根本不存在的“幽灵订单”，导致库存被错误核销！

我们需要一个**不引入笨重分布式事务协议（如 2PC/XA）、在 PostgreSQL + Go 生态下稳定可控、且能让零分布式基础工程师一眼看懂并独立排障**的可靠性方案。

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A：Transactional Outbox（本地消息表 + Relay 轮询，推荐） | 方案 B：应用层直接双写 + 内存异步重试 | 方案 C：CDC 日志捕获（Debezium + Kafka Connect） | 方案 D：RocketMQ 事务半消息（Half Message） |
| :--- | :--- | :--- | :--- | :--- |
| **核心思路** | 在同一个 PostgreSQL 本地事务内同时写 `orders` 与 `outbox_events`；独立 `outbox-relay` 进程用 `FOR UPDATE SKIP LOCKED` 扫描待发记录投递到 Redpanda | Service 写完 PG 后直接 `ProduceSync` 发 Redpanda，失败则塞进 Go Channel 后台重试 | 写 `outbox_events` 后，由 Debezium 读取 PostgreSQL Logical Replication WAL 日志实时推送至 Kafka | 先发 Half Message 到 Broker，本地事务成功后再发 Commit，Broker 定时反查业务状态 |
| **一致性保证** | **强原子绑定 + 至少一次（At-least-once）**：只要订单落盘，事件 100% 落盘；配合消费者幂等表实现业务“精确一次” | **弱（会丢单）**：进程重启、宕机或 OOM 时内存重试队列瞬间清空，静默丢单 | **强（At-least-once）**：基于 WAL 变更流，零轮询延迟（毫秒级） | **强（At-least-once）**：协议原生支持 |
| **基础设施复杂度** | **极低**：零新增中间件，复用现有 PostgreSQL + 一个纯 Go `outbox-relay` 进程 | 极低，但数据不可靠 | **高**：需额外运维 JVM 系的 Kafka Connect + Debezium + 开启 PG `wal_level=logical` + 监控 Replication Slot 防止磁盘爆满 | **中~高**：需将消息队列引擎从 Kafka/Redpanda 切换为 RocketMQ，并侵入实现反查回调接口 |
| **可观测性与排障** | **极佳**：`SELECT * FROM outbox_events WHERE status != 'SENT'` 一行 SQL 立查全部积压与失败原因；还可直接存 W3C `trace_parent` 串联 Jaeger 全链路 | 差：失败记录在日志或内存里难对账 | 中：排查需跨越 PG Slot、Debezium Connector、Kafka 三层 | 中：需查 Broker 半消息日志与回查接口 |
| **吞吐与延迟上限** | 中~高（批量 50~500 条 + 部分索引 Partial Index，单库轻松支撑数千 TPS，端到端延迟 10~100ms） | 高（但不可靠） | 极高（数万 TPS，亚 10ms 延迟） | 高 |

---

## 3. 最终决策（Decision）

我们决定在 `FlashFlow V2` 采纳 **方案 A：Transactional Outbox（本地消息表 + 独立 `outbox-relay` 轮询中继）**，并落地以下五项生产级工程细节：

1. **严格同事务写入（无库存行锁）**：`order-api` 在同一 PostgreSQL 事务内仅执行 `INSERT INTO orders` 和 `INSERT INTO outbox_events`，**全程不碰 `inventory` 表**，彻底消除 V1 的单行排他锁瓶颈。
2. **部分索引（Partial Index）锁死扫描成本**：为 `outbox_events` 建立 `WHERE status IN ('PENDING', 'PROCESSING')` 部分索引。即使历史表累积百万条 `SENT` 记录，Relay 扫描索引树也只包含当前未发出的寥寥数条热数据，恒定微秒级。
3. **`FOR UPDATE SKIP LOCKED` 水平扩展与崩溃自愈**：`outbox-relay` 使用 CTE `SELECT ... FOR UPDATE SKIP LOCKED` 将待发批次原子推进为 `PROCESSING` 后立刻提交释放数据库锁，再执行 Redpanda 网络 I/O；同时自动捞回超过 30 秒未完成的僵尸 `PROCESSING` 记录，支持多实例并发部署且抗进程崩溃。
4. **W3C `trace_parent` 跨异步表续接链路**：`order-api` 写 `outbox_events` 时把当前 OpenTelemetry `traceparent` 存入数据库列，`outbox-relay` 读出后还原父 SpanContext 并写入 Redpanda Kafka Header，实现 **HTTP → Outbox → Redpanda → Consumer → gRPC** 完整单一 `trace_id` 瀑布图！
5. **与下游幂等形成闭环**：Outbox 天然提供 **At-least-once（至少一次）** 投递（例如 Relay 发完 Redpanda 后在更新 `SENT` 前崩溃，重启后会重发一次），因此下游 `order-consumer` 必须通过 `consumed_events(event_id)` 唯一主键去重，`inventory-rpc` 再通过 `inventory_deductions(idempotency_key)` 兜底，双重保障绝不重复扣库存。

```mermaid
sequenceDiagram
    participant API as order-api (:8082)
    participant PG as PostgreSQL (orders + outbox_events)
    participant Relay as outbox-relay
    participant MQ as Redpanda (order.created)
    participant Con as order-consumer

    API->>PG: BEGIN TX: INSERT orders + INSERT outbox_events (含 traceparent) -> COMMIT
    API-->>API: 立即返回 202 Accepted (毫秒级)
    loop 每 80ms / 积压时全速连扫
        Relay->>PG: UPDATE ... WHERE id IN (... FOR UPDATE SKIP LOCKED) SET status='PROCESSING'
        Relay->>MQ: ProduceSync (带 traceparent Header, RequiredAcks=AllISR)
        alt 发送成功
            Relay->>PG: UPDATE outbox_events SET status='SENT', sent_at=NOW()
        else 发送失败
            Relay->>PG: 指数退避回写 PENDING (超上限标 DEAD)
        end
    end
    MQ->>Con: 消费事件 + consumed_events 幂等去重 + 手动提交 Offset
```

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - **100% 杜绝双写静默丢单**：订单落库与消息待发具备 PostgreSQL 级原生原子性。
  - **极简运维与高透明度**：零新增 JVM 基础设施，对账 SQL 一眼看穿全链路待发/已发/死信状态。
  - **端到端异步延迟低至 ~50~150ms**：在压测峰值时 Relay 自动连续满批排空，无需等待定时器休眠。
- **接受的代价与缓解措施**：
  - **代价 1（表膨胀风险）**：`outbox_events` 只增不减，长期运行会膨胀磁盘。
    - *缓解*：生产环境配置每日定时归档/清理任务（如 `DELETE FROM outbox_events WHERE status = 'SENT' AND sent_at < NOW() - INTERVAL '7 days'`），或按天做 PostgreSQL 分区表（`DROP PARTITION` 秒级回收空间）。
  - **代价 2（空转轮询开销）**：空闲期每 80~200ms 产生 1 次轻量查询。
    - *缓解*：依赖部分索引每次查询耗时 < 0.2ms；在业务完全空闲时也可结合 PostgreSQL `LISTEN/NOTIFY` 降低轮询频率。
- **何时推翻本决策（演进红线）**：
  1. 当单一 PostgreSQL 写入 `outbox_events` 超过 **5,000~10,000 TPS**、轮询带来的 DB CPU/IOPS 占比超过 15% 时，应将 `outbox-relay` 平滑升级为 **方案 C（Debezium PostgreSQL WAL Logical Replication CDC）**——此时表结构 `outbox_events` 几乎无需修改，业务代码零侵入！
