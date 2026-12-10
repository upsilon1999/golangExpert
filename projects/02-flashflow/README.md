# 项目二：`FlashFlow` — 演进式高并发秒杀与订单履约系统

> **所属阶段**：Stage 2（V1 模块化单体）→ Stage 3（V2 高并发分布式演进）  
> **核心定位**：拒绝“一上来就堆微服务”的简历驱动开发，完整亲历 **“干净的模块化单体（V1）→ 用项目一 `GoPulse` 压测打爆 → 定位行锁与连接池瓶颈 → 演进到 Redis Lua + Redpanda + Transactional Outbox + gRPC（V2）→ 同机量化复测对比（吞吐提升 51.6x，503 雪崩归零）”** 的真实资深架构师成长路径。

---

## 1. 演进路线图与双版本目录导航

| 版本目录 | 监听端口 | 对应阶段 | 核心技术栈 | 架构状态与演进定位 |
| :--- | :---: | :---: | :--- | :--- |
| **[`v1-monolith/`](./v1-monolith/README.md)**（已落地） | `:8081` | Stage 2 | Gin + `pgx/v5 + sqlc` + PostgreSQL 16 + Redis 7 + JWT/RBAC + Prometheus `/metrics` | **模块化单体**：强一致本地 ACID 事务、游标分页、Cache-Aside + 防穿透；用 `GoPulse` 实测暴露热点单行锁与连接池天花板（`81.8 RPS`，81 次 `503`） |
| **[`v2-distributed/`](./v2-distributed/README.md)**（已落地） | `:8082` + `:9091` (gRPC) | Stage 3 | Redis Lua + Redpanda (Kafka) + `twmb/franz-go` + Transactional Outbox + gRPC + OpenTelemetry + Jaeger + Grafana | **高并发分布式演进版**：读热点 `singleflight`、写热点 Redis Lua 预扣、无行锁 Order+Outbox、异步削峰与独立库存 gRPC 服务（**`4,224 RPS`、0 次 `503`、0 超卖、0 丢单**） |

> **端口零冲突设计**（对齐 [`docs/design/03-infra-and-docker-design.md`](../../docs/design/03-infra-and-docker-design.md)）：`v1-monolith` (`:8081`) 与 `v2-distributed` (`:8082` / `:9091`) 端口完全错开，可在同一台 32GB 宿主机上并行启动做同机横向压测对比，并在 Grafana 同屏查看对比曲线！

---

## 2. 必读文档与 ADR 决策清单

1. **V1 模块化单体全套资料**：
   - 运行与实操手册：[`v1-monolith/README.md`](./v1-monolith/README.md)
   - V1 架构深度导读：[`docs/v1-architecture.md`](./docs/v1-architecture.md)
   - V1 压测打爆与瓶颈诊断报告：[`docs/v1-loadtest-postmortem.md`](./docs/v1-loadtest-postmortem.md)
2. **V2 分布式演进全套资料**：
   - 运行与实操手册：[`v2-distributed/README.md`](./v2-distributed/README.md)（四服务一键启停、Jaeger/Redpanda/Grafana 实时观察指南）
   - V2 分布式架构深度导读：[`docs/v2-architecture.md`](./docs/v2-architecture.md)（Redis Lua、Outbox `SKIP LOCKED`、手动 Commit、双重幂等与跨 4 进程 W3C `traceparent` 串联）
   - **V1 vs V2 同机压测对比报告**：[`docs/v1-vs-v2-benchmark.md`](./docs/v1-vs-v2-benchmark.md)（同机 15 连接池实测对比、四层一致性对账与架构演进复盘）
3. **架构决策记录（ADR 全家桶）**：
   - [`docs/adr/001-modular-monolith-first.md`](./docs/adr/001-modular-monolith-first.md) — 为什么先做模块化单体再拆微服务？
   - [`docs/adr/002-pgx-sqlc-over-orm.md`](./docs/adr/002-pgx-sqlc-over-orm.md) — 为什么选 `pgx/v5 + sqlc` 而不是直接上 ORM？
   - [`docs/adr/003-transactional-outbox.md`](./docs/adr/003-transactional-outbox.md) — 为什么引入 Transactional Outbox 而不是直接双写 Kafka？
   - [`docs/adr/004-grpc-inventory-split.md`](./docs/adr/004-grpc-inventory-split.md) — 为什么拆分独立库存 gRPC 服务及契约演化规范？

---

## 3. 30 秒快速体验 FlashFlow V2 全链路与同机对比（Windows PowerShell）

```powershell
# 1. 启动本机全套 Docker 基础设施（PostgreSQL + Redis + Redpanda + OTel/Prometheus/Grafana/Jaeger）
Set-Location E:\workspace\golangExpert\infra
docker compose --profile all up -d

# 2. 一键编译并启动 FlashFlow V2 四个核心服务（order-api :8082 / inventory-rpc :9091 / outbox-relay / order-consumer）
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
powershell -ExecutionPolicy Bypass -File .\scripts\start-v2.ps1

# 3. 运行 GoPulse 同机压测与零超卖/零丢单最终一致性验收（如同时启动了 V1 :8081 将自动并排对比）
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark-v1-vs-v2.ps1

# 4. 打开三大本机可视化观测面板：
#    - Jaeger 全链路火焰图 : http://localhost:16686
#    - Redpanda MQ 控制台  : http://localhost:8085
#    - Grafana V1 vs V2 面板: http://localhost:3000 (admin/admin -> FlashFlow V1 vs V2 Distributed Pipeline)
```
