# 02 — Milestone 2 交付规格（Infra + Stage 2 & 3 + 项目二 `FlashFlow` V1→V2）

> **阶段目标**：搭建 32GB 本机 Docker 中间件与可观测性底座，系统补齐后端核心内功（`net/http` → Gin、PostgreSQL + `pgx/v5 + sqlc`、Redis、Clean Architecture），从零攻克消息队列（Redpanda/Kafka）、分布式一致性（Lua + Outbox）、gRPC 拆分、高可用治理与可观测性，完成 `FlashFlow` 从 V1 单体到 V2 分布式的全链路实战演进。

---

## 任务拆解清单（共 7 个小任务，逐个按三阶段闭环交付）

### `M2-T1`：`infra/` 本机 Docker Compose 分层编排底座
- **产出文件**：
  - `infra/docker-compose.yml`（严格遵循 `docs/design/03-infra-and-docker-design.md` 的 Profiles 与端口分配）
  - `infra/.env.example`、`infra/README.md`（PowerShell 启停、检查与重置指南）
  - `infra/postgres/init/01-init-databases.sql`（自动创建 `flashflow` 与 `aethergate` 库并开启 `vector` 与 `pg_stat_statements` 扩展；compose 启动参数预加载 `shared_preload_libraries=pg_stat_statements`）
  - `infra/prometheus/prometheus.yml`、`infra/otel/otel-collector-config.yaml`、`infra/grafana/provisioning/*`
- **验收门禁**：各 Profile（`core` / `mq` / `observability` / `all`）配置合法无语法错误，健康检查齐备，端口与设计文档 100% 一致，零端口冲突。

### `M2-T2`：Stage 2A — `net/http` 底层原理 → Gin 生产架构与 Clean Architecture
- **产出文件**：
  - `docs/02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md`
  - `docs/02-backend-engineering/02-gin-production-architecture.md`
  - `docs/02-backend-engineering/labs/lab01-stdlib-http-server/`（纯 Go 1.22+ `net/http` 实现洋葱中间件 + 优雅停机 + 超时控制）
- **必覆盖核心点**：
  - Go `net/http` 连接模型、`http.Handler` 组合、`http.Client` 复用与 `Body.Close()` 泄漏坑、OS Signal 优雅停机。
  - 从 `net/http` 平滑过渡到 **Gin**、统一错误处理、`log/slog` 结构化日志、务实版 Clean Architecture 分层与手动 DI（对比 NestJS）。
- **验收门禁**：`lab01` 可编译并通过 `httptest` 与 `-race` 验证；学员能清晰画出请求穿过中间件→Handler→Service→Repository 的依赖方向图。

### `M2-T3`：Stage 2B — PostgreSQL 深度实战（`pgx/v5 + sqlc` + 百万级大表优化）+ Redis 缓存与安全鉴权
- **产出文件**：
  - `docs/02-backend-engineering/03-postgresql-internals-and-sqlc.md`
  - `docs/02-backend-engineering/04-redis-caching-and-auth-security.md`
  - `docs/02-backend-engineering/labs/lab02-pg-lock-and-sqlc/`（含 2 个实验：① 并发扣款/超卖复现与 `FOR UPDATE`/乐观锁对比；② 百万级数据灌库脚本 + 深分页 `OFFSET` / 缺失联合覆盖索引慢接口优化实操）
  - 增量更新 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`（追加 Stage 2 后端/DB/缓存术语与 AI 约束红线）
- **必覆盖核心点**：
  - B-Tree 索引、MVCC、事务隔离级别、行锁与死锁、**百万级大表慢查询专项**（联合索引最左前缀、回表与覆盖索引 `INCLUDE`、索引失效典型写法、`EXPLAIN (ANALYZE, BUFFERS)` 解读、**深分页 `OFFSET` 改游标分页 Keyset Pagination**、大表 `COUNT(*)` 思路、大结果集流式游标防 OOM、`pg_stat_statements` 查 Top 慢 SQL）、`pgxpool` 调优、`sqlc` 工作流与迁移。
  - Redis Cache-Aside、穿透/击穿/雪崩防御、JWT Access/Refresh 双 Token 与 RBAC、SQL 注入与常见 Web 安全边界。
- **验收门禁**：文档不假设读者懂数据库事务与执行计划原理；学员在本地 Docker PostgreSQL 跑完百万级数据实验后，能亲眼将深分页/全表扫描接口从秒级优化至毫秒级，并更新 Stage 2 术语红线清单。

### `M2-T4`：项目二 V1 — `projects/02-flashflow/v1-monolith`（模块化单体 + 压测打爆诊断）
- **产出文件**：
  - `projects/02-flashflow/v1-monolith/`（完整 Gin + `pgx/v5 + sqlc` + Redis 单体服务，监听 `:8081`）
  - `projects/02-flashflow/docs/v1-loadtest-postmortem.md`（使用项目一 `GoPulse` 压测 V1 的操作步骤、故障现象复现与瓶颈诊断报告）
  - `projects/02-flashflow/docs/adr/001-modular-monolith-first.md`、`002-pgx-sqlc-over-orm.md`
- **验收门禁**：完整实现用户认证、商品查询、秒杀下单、订单查询；暴露 Prometheus `/metrics`；可通过脚本复现高并发下数据库连接打满与延迟飙升，为 V2 演进铺垫真实动机。

### `M2-T5`：Stage 3A — 消息队列零基础精讲（Redpanda/Kafka）+ 分布式一致性 + gRPC 拆分
- **产出文件**：
  - `docs/03-distributed-arch/01-mq-from-zero-with-redpanda.md`
  - `docs/03-distributed-arch/02-distributed-consistency-and-locks.md`
  - `docs/03-distributed-arch/03-grpc-and-service-boundaries.md`
  - `docs/03-distributed-arch/labs/lab01-redpanda-zero-to-one/`（零基础 Producer/Consumer Group/Rebalance/幂等去重实验）
- **必覆盖核心点**：
  - **严格面向 MQ 零基础**：先讲“为什么需要队列”，再配图讲透 Topic / Partition / Offset / Consumer Group / 顺序性 / At-least-once / 幂等 / DLQ，引导打开 Redpanda Console (`:8085`) 肉眼观察消息流转。
  - Redis Lua 原子预扣、分布式锁陷阱、Transactional Outbox 模式解决双写一致性。
  - 何时不该拆微服务、Protobuf 契约演化、gRPC 拦截器与 Context 超时传递。
- **验收门禁**：零 MQ 基础的前端工程师仅凭 `01-mq-from-zero-with-redpanda.md` 就能理解分区与消费者组并独立跑通 `lab01`。

### `M2-T6`：Stage 3B — 高可用稳定性工程、可观测性实战与慢接口 10 分钟排障 SOP
- **产出文件**：
  - `docs/03-distributed-arch/04-resilience-and-observability.md`
  - 增量更新 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`（追加 Stage 3 MQ/分布式/高可用/可观测性术语与 AI 约束红线）
- **必覆盖核心点**：
  - 限流（令牌桶 vs 滑动窗口、单机 vs Redis 分布式）、熔断器状态机、`singleflight` 防缓存击穿、带 Jitter 的指数退避重试、`errgroup` 并发扇出降串行 RT。
  - OpenTelemetry Go SDK 埋点、Prometheus RED 指标、Grafana 面板解读与 Jaeger 全链路 Span 排障步骤。
  - **《接口变慢 10 分钟系统排障决策树（SOP）》**（配 Mermaid 决策流程图，打通 压测复现 → Jaeger 定层 → Go `pprof` / DB `EXPLAIN (ANALYZE, BUFFERS)` + 锁等待视图 → 量化复测）。
- **验收门禁**：每项高可用模式均有清晰状态机/流程图、Go 实现代码及反模式提示；排障 SOP 可直接指导真实工作中的慢接口定位；已更新 Stage 3 术语红线清单。

### `M2-T7`：项目二 V2 — `projects/02-flashflow/v2-distributed`（高并发分布式演进版）
- **产出文件**：
  - `projects/02-flashflow/v2-distributed/`（含 `order-api` `:8082`、`outbox-relay`、`order-consumer`、`inventory-rpc` `:9091`）
  - `projects/02-flashflow/docs/v1-vs-v2-benchmark.md`（同机压测对比指南与架构演进复盘）
  - `projects/02-flashflow/docs/adr/003-transactional-outbox.md`、`004-grpc-inventory-split.md`
- **验收门禁**：完整跑通“秒杀请求 → 限流 → Redis Lua 预扣 → PG 事务写订单+Outbox → Relay 发 Redpanda → Consumer 幂等消费 → gRPC 核销库存 → Jaeger 全链路串联 + Grafana 可视化”，`go vet` 与单元测试全通过，并发下零超卖、零丢单。
