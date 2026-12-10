# ADR-004：为什么将库存服务拆分为独立 gRPC 微服务（`inventory-rpc`），以及服务间契约演化规范？

- **状态**：已采纳（Accepted）
- **所属项目**：`02-flashflow`（V2 分布式演进版）
- **关联阶段**：`Stage 3A`（gRPC 服务拆分与边界划定）

---

## 1. 背景与约束（Context）

在 `ADR-001` 中，我们坚持 V1 阶段先采用模块化单体，并在 `migrations/000001_init_schema.up.sql` 中预先将 `products` 与 `inventory` 分表存储。而在 `FlashFlow V1` 压测诊断（[`../v1-loadtest-postmortem.md`](../v1-loadtest-postmortem.md)）中，我们明确观测到了单体架构的两大痛点：

1. **故障域耦合（Blast Radius）**：秒杀写入路径对 `inventory` 表的强行锁竞争打满了全局唯一的 `pgxpool`（15 条连接），直接连坐拖垮了同进程里的用户登录、商品详情浏览和订单查询接口。
2. **扩缩容维度不同**：
   - `order-api`（入口接流）是 **CPU/网络 I/O 密集、瞬时洪峰极高** 的无状态接入层，需要弹性横向扩容；
   - `inventory`（权威库存账本）是 **写竞争高度集中、强一致与防重幂等要求最高** 的核心资产域，未来不仅服务于秒杀订单，还要承接普通商城下单、购物车预占、售后退货回补、仓库盘点等多方调用。

因此，在 V2 架构演进中，我们需要将 **权威库存核销域** 剥离为独立进程 `inventory-rpc`（监听 `:9091`），并确定 `order-consumer` 与 `inventory-rpc` 之间的服务间通信协议与契约演进规范。

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A：独立进程 + gRPC / Protobuf（推荐） | 方案 B：独立进程 + 内部 HTTP/JSON REST | 方案 C：不拆分，Consumer 直接在进程内写 `inventory` 表 |
| :--- | :--- | :--- | :--- |
| **核心思路** | 以 `proto/inventory/v1/inventory.proto` 作为唯一强类型契约，经 HTTP/2 多路复用 + 二进制 Protobuf 通信，配合拦截器统一实现 Trace/超时/日志/错误码 | 用 Gin 暴露内部 JSON API，Consumer 用 `net/http` 发 JSON 请求 | `order-consumer` 直接复用 SQL 更新 `inventory` 表，无独立库存服务 |
| **性能与连接效率** | **极高**：单 TCP 长连接上 HTTP/2 多路复用，二进制序列化体积小 3~5x、CPU 开销低，高吞吐下延迟抖动极小 | 中：JSON 文本编解码分配大量临时对象（GC 压力更高），HTTP/1.1 并发依赖更多 TCP 连接 | 最高（零网络跳数），但丧失服务边界与多业务复用能力 |
| **契约强类型与演进安全** | **极强**：编译期强制校验字段类型与枚举值；`reserved` 字段编号机制从语法层防破坏性变更 | 弱：字段拼写错误、类型变更（`int64` vs `string`）往往要到线上运行时才暴露 | 仅限单仓库内部 Go 代码复用，无法跨团队/跨语言共享 |
| **超时级联取消（Deadline Propagation）** | **原生支持**：Client `context.WithTimeout` 自动编码进 HTTP/2 `grpc-timeout` Header，超时后 Server 侧 `ctx.Done()` 立即触发中断慢 SQL！ | 需手动约定自定义 Header 并自行解析，极易漏传 | 进程内天然传递，但缺乏跨服务边界隔离 |
| **学习/运维成本** | 中（需理解 Proto3、gRPC 状态码、Interceptor、健康探针） | 低（前端工程师最熟悉，可直接用 curl 调试） | 最低 |

---

## 3. 最终决策（Decision）

我们决定在 `FlashFlow V2` 中采用 **方案 A：独立 `inventory-rpc` 服务 + gRPC / Protobuf（监听 `:9091`）**，并确立以下服务边界与契约治理规范：

### 3.1 清晰的服务所有权边界（Data Ownership）
- **`inventory` 与 `inventory_deductions` 表的唯一权威写入口归属 `inventory-rpc`**（除管理员压测重置工具外，其他业务服务禁止绕过 RPC 偷偷扣减库存）。
- **`inventory-rpc` 自带防重幂等盾牌**：通过 `inventory_deductions(idempotency_key)` 唯一约束，即使 `order-consumer` 因网络超时发起 3 次退避重试，`inventory-rpc` 也只核销一次库存，重复请求安全返回 `DEDUCT_STATUS_DUPLICATE_REQUEST`。
- **面向消费者的完整保护链**：`order-consumer` 调用 `inventory-rpc` 时强制经过 **三态熔断器（Circuit Breaker）→ 带 Full Jitter 指数退避重试 → 严格 `Context` 超时（默认 1.5s）→ Client Tracing Interceptor 透传 `traceparent`**。

### 3.2 Protobuf 契约向后兼容演化红线（必须严格执行）
所有针对 `proto/inventory/v1/inventory.proto` 的修改必须遵守四条铁律：
1. **永不更改已有字段的编号（Tag Number）与基础类型**：Protobuf 序列化靠编号而非字段名识别，改编号等于破坏线上正在运行的旧版 Client/Server！
2. **废弃字段必须永久封存（`reserved`）**：如 `inventory.proto` 中演示的 `reserved 99; reserved "legacy_warehouse_code";`，防止后续同事误用旧编号导致反序列化数据错乱。
3. **枚举 `0` 值必须固定为 `*_UNSPECIFIED`**：Proto3 未赋值字段默认为 `0`；若把 `0` 设为 `SUCCEEDED`，旧版客户端漏传字段会被服务端误判为成功！
4. **破坏性重构必须升级 Package 版本号**：如从 `inventory.v1` 升至 `inventory.v2`，双版本并存灰度切换。

### 3.3 gRPC 错误码与业务状态分层规范
- **业务确定性结果（非故障）→ 返回 `codes.OK` + 明确业务枚举**：例如“库存不足（`INSUFFICIENT_STOCK`）”“幂等重复（`DUPLICATE_REQUEST`）”均属于合法业务响应，**绝不能触发熔断器跳闸或重试！**
- **传输/系统故障 → 返回标准 gRPC Status Code**：
  - `codes.InvalidArgument`：客户端参数错误（**不可重试**）；
  - `codes.DeadlineExceeded` / `codes.Unavailable` / `codes.ResourceExhausted`：超时或瞬时过载（**触发退避重试 + 计入熔断器失败次数**）。

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - **故障域彻底隔离**：即使 `inventory-rpc` 模拟 30ms 慢核销甚至短暂宕机，`order-api`（`:8082`）依然能够以毫秒级响应正常承接流量，消息安全积压在 Redpanda 中等待恢复后自动追平，彻底终结 V1 的连坐雪崩。
  - **跨服务全链路可观测**：通过 `ClientTracingInterceptor` / `ServerTracingInterceptor` 自动透传 W3C `traceparent`，在 Jaeger 中清晰区分“耗时到底花在 Redpanda 排队、gRPC 网络、还是 `inventory-rpc` 内部 PG 事务”。
  - **强类型契约 + 原生超时取消**：杜绝跨服务 JSON 字段漂移与僵尸慢查询。
- **接受的代价与缓解措施**：
  - **代价 1（本地开发需启动多进程）**：相比 V1 单进程，V2 需要启动 4 个进程。
    - *缓解*：提供 `scripts/start-v2.ps1` / `scripts/stop-v2.ps1` 一键启停与日志归集，并保留独立 `cmd/*` 入口供逐个调试。
  - **代价 2（gRPC 负载均衡陷阱）**：HTTP/2 是长连接，传统 L4（TCP 层）负载均衡无法按请求粒度把流量均匀分摊给多个 `inventory-rpc` 实例。
    - *缓解*：本地单实例无需担心；未来上生产 Kubernetes 多副本时，必须配合 **L7 负载均衡（Envoy / Service Mesh）或 gRPC 客户端解析（DNS/etcd Resolver + `round_robin`）**。
- **何时推翻本决策（演进红线）**：
  1. 若系统最终发现根本没有其他调用方复用库存域，且团队规模缩减至 1~2 人维护极低并发业务，可将 `inventory-rpc` 的 Go 实现直接内联回 `order-consumer`（由于已采用接口抽象，内联回归成本极低）。
  2. 若需要向外部第三方合作伙伴（非内网浏览器/合作伙伴系统）开放库存查询接口，则应在边界网关层增加 **gRPC-Gateway / REST 门面**，而保持内网服务间继续走 gRPC。
