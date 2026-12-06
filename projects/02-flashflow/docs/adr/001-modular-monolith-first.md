# ADR-001：为什么先做模块化单体（Modular Monolith），而不是一开始就拆微服务？

- **状态**：已采纳（Accepted）
- **所属项目**：`02-flashflow`
- **关联阶段**：`Stage 2`（V1 单体起点 → 为 Stage 3 V2 演进铺路）

---

## 1. 背景与约束（Context）

`FlashFlow` 是一个高并发秒杀与订单履约系统，涵盖三大核心业务域：**用户与安全鉴权（Auth）**、**商品与库存（Product & Inventory）**、**秒杀下单与订单查询（Order）**。

在项目启动的 V1 阶段，我们面临以下真实工程背景与约束：
1. **业务边界仍在演进**：商品字段、限购规则、订单状态机与风控逻辑在早期需求变化频繁。如果在尚未摸清领域边界时就拆成 3~4 个独立微服务，每一次字段调整都需要跨仓库修改 Protobuf 契约、协调多服务发版与回滚。
2. **团队/个人研发与运维带宽有限**：微服务不是免费的午餐。只要一拆服务，就会立刻引入**分布式事务（跨库无免费 ACID）、网络分区/超时重试、服务发现、全链路追踪、多进程部署监控**五大额外复杂度。
3. **教学与架构演进约束**：对于从前端/全栈切入 Go 后端的工程师来说，最危险的误区是“简历驱动开发（Resume-Driven Development）”——还没跑过一次压测、还没看清 PostgreSQL 连接池和行锁天花板在哪，就先堆上 Kafka + gRPC + K8s。**任何架构升级都必须有量化的压测瓶颈证据支撑！**

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A：模块化单体（Modular Monolith，推荐） | 方案 B：大泥球单体（Big Ball of Mud） | 方案 C：一步到位微服务（Microservices Day-1） |
| :--- | :--- | :--- | :--- |
| **核心思路** | 单一 Go 进程与单一 PostgreSQL 库部署，但代码内部通过 `domain` / `service` / `repository` / `transport` 与按业务域隔离的 Service + 消费方小接口划清模块边界 | 所有代码平铺在一个 `handlers/` 与 `models/` 包，Handler 直接拼 SQL、全局共享 DB 变量、各业务互相跨表改字段 | V1 第一天就拆出 `user-svc`、`product-svc`、`inventory-svc`、`order-svc`，服务间通过 gRPC + MQ 通信 |
| **一致性保证** | **强一致 ACID**：库存扣减与订单创建天然处于同一 PostgreSQL 本地事务内，开发与排查极简 | 同样具备本地 ACID，但因为事务边界混乱、逻辑耦合，极易产生长事务死锁 | **丧失本地 ACID**：跨库下单必须立刻引入 Outbox / Saga / 最终一致性与幂等去重，代码复杂度飙升 3~5 倍 |
| **性能与延迟** | 进程内函数调用（纳秒级，零序列化/网络跳数），在中等并发下性能极佳 | 初期快，但很快因隐式耦合与 N+1 慢查询腐化 | 多跳网络 RPC + 序列化增加常驻延迟；高并发写热点需配合 Redis Lua + MQ 削峰才能体现优势 |
| **未来拆分成本** | **低**：因为 Service 间只依赖小接口（如 `ProductCacheStore`、`TxRunner`），V2 拆分 `inventory-rpc` 时只需把本地方法替换成 gRPC Adapter | **极高（推倒重写）**：牵一发而动全身，无法剥离出独立表和接口 | 无需再拆，但前期 70% 时间耗在基础设施而非业务价值上 |
| **复杂度 / 维护成本** | **低**（单二进制构建、单一 `go test -race ./...`、单一端口 `:8081`） | 初期极低，3 个月后失控 | **高**（多服务启停、联调、契约治理、分布式排障） |

---

## 3. 最终决策（Decision）

我们决定在 `FlashFlow V1` 阶段采纳 **方案 A：模块化单体（Modular Monolith）**，并严格执行四条工程纪律：

1. **进程合、边界分**：部署为单一 Go 服务（监听 `:8081`），但在 `internal/` 中严格按 Clean Architecture 单向依赖划分 `domain → service → repository/cache/auth → transport/httpapi`，绝不允许 `domain` 导入 `gin` 或 `pgx`。
2. **Schema 面向演进预留**：在 `migrations/000001_init_schema.up.sql` 中，将 `products` 与 `inventory` 拆表存储（而非把库存列直接塞进 `products` 表），并预留 `reserved_stock` 与 `version` 字段——这样在 V2 将库存服务拆分为独立 gRPC 服务（`inventory-rpc`）时，数据结构平滑衔接、无需大改！
3. **消费方定义小接口 + 手动 DI**：在 `cmd/server/main.go`（Composition Root）统一装配全部依赖，避免隐式全局变量，让 V1 既有极速零 DB 单元测试，又具备随时把本地仓储切换为远程客户端的扩展缝隙。
4. **先暴露真实天花板，再决定怎么拆**：在 V1 内置 Prometheus `/metrics`（含 `pgxpool` 连接池水位与 RED 指标），使用项目一 `GoPulse` 真实打爆 V1 单体，用量化数据证明究竟是哪一层先撑不住（详见 [`../v1-loadtest-postmortem.md`](../v1-loadtest-postmortem.md)）。

```mermaid
flowchart LR
    subgraph V1["V1：模块化单体（当前决策）"]
        API["Gin HTTP 层 (:8081)"] --> AuthS["AuthService"]
        API --> ProdS["ProductService"]
        API --> OrdS["OrderService"]
        OrdS --> PG[("PostgreSQL<br/>单库本地 ACID 事务")]
        ProdS --> RD[("Redis Cache-Aside")]
    end

    V1 -- "触发演进红线：<br/>GoPulse 压测证实热点行锁打满连接池" --> V2["V2：按瓶颈精准拆分<br/>Redis Lua 预扣 + Outbox + Redpanda + inventory-rpc"]
```

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - 1 个 Go 二进制 + `docker compose --profile core up -d`（仅 PG + Redis）即可在 30 秒内完成全链路开发、测试与验收。
  - 秒杀下单天然享受 PostgreSQL 本地 ACID 事务保护，在 `pessimistic` 模式下 100% 保证零超卖、零孤儿订单，且支持幂等重试。
  - 清晰的代码边界让前端转型学员真正掌握后端分层架构，而不是在第一周就被分布式基础设施淹没。
- **接受的代价与缓解措施**：
  - **代价（写热点物理上限）**：所有秒杀流量直接撞向 PostgreSQL 同一行库存记录的悲观行锁（`SELECT ... FOR UPDATE`），同步事务串行排队会迅速耗尽 `pgxpool` 连接池（默认 15~20 条连接），导致下单接口 RT 飙升甚至拖垮同进程里的商品查询/登录接口（**共享连接池故障域耦合**）。
  - **V1 缓解措施**：为每次下单事务绑定硬超时（`DB_QUERY_TIMEOUT`）防止请求无限积压，并在 `/metrics` 实时暴露 `flashflow_db_pool_empty_acquire_total` 与 `http_request_duration_seconds` 供压测诊断。
- **何时推翻本决策（演进到 V2 分布式的量化红线）**：
  1. **单一热点 SKU 瞬时并发超过连接池承载极限**：实测秒杀写入 P95 延迟超过 `200ms`，或出现 `503 DB_OVERLOADED`（`pgxpool` 耗尽超时），说明同步写库已触及数据库行锁天花板 → 必须引入 **Redis Lua 内存原子预扣 + Redpanda (Kafka) 异步削峰**！
  2. **写热点开始污染核心读接口（故障域隔离需求）**：下单连接池被打满导致登录/商品列表响应变慢 → 必须将高并发写入链路与库存核销链路拆分为独立服务（`order-api` + `order-consumer` + `inventory-rpc`）。
  3. **需要对接多下游履约系统（优惠券、积分、风控、通知）**：同步事务里绝不能再塞远程 RPC → 必须引入 **Transactional Outbox + 事件驱动架构**解耦。
