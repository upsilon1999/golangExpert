# 项目二：`FlashFlow` — 演进式高并发秒杀与订单履约系统

> **所属阶段**：Stage 2（V1 模块化单体）→ Stage 3（V2 高并发分布式演进）  
> **核心定位**：拒绝“一上来就堆微服务”的简历驱动开发，完整亲历 **“干净的模块化单体（V1）→ 用项目一 `GoPulse` 压测打爆 → 定位行锁与连接池瓶颈 → 演进到 Redis Lua + Redpanda + Transactional Outbox + gRPC（V2）→ 同机量化复测对比”** 的真实资深架构师成长路径。

---

## 1. 演进路线图与双版本目录导航

| 版本目录 | 监听端口 | 对应阶段 | 核心技术栈 | 架构状态与演进定位 |
| :--- | :---: | :---: | :--- | :--- |
| **[`v1-monolith/`](./v1-monolith/README.md)**（当前已落地） | `:8081` | Stage 2 | Gin + `pgx/v5 + sqlc` + PostgreSQL 16 + Redis 7 + JWT/RBAC + Prometheus `/metrics` | **模块化单体**：强一致本地 ACID 事务、游标分页、Cache-Aside + 防穿透；用 `GoPulse` 实测暴露热点单行锁与连接池天花板 |
| `v2-distributed/`（即将于 `M2-T7` 落地） | `:8082` + `:9091` (gRPC) | Stage 3 | Redis Lua + Redpanda (Kafka) + `twmb/franz-go` + Transactional Outbox + gRPC + OpenTelemetry + Jaeger | **高并发分布式演进版**：读热点 `singleflight`、写热点 Redis Lua 预扣、异步削峰、独立库存 gRPC 服务与全链路观测 |

> **端口零冲突设计**（对齐 [`docs/design/03-infra-and-docker-design.md`](../../docs/design/03-infra-and-docker-design.md)）：`v1-monolith` (`:8081`) 与未来的 `v2-distributed` (`:8082` / `:9091`) 端口完全错开，届时可在同一台 32GB 宿主机上并行启动做同机横向压测对比！

---

## 2. 必读文档与 ADR 决策清单

1. **V1 运行与实操手册**：[`v1-monolith/README.md`](./v1-monolith/README.md) — Windows PowerShell 启动步骤、预设测试账号、完整 API 清单、全套单元测试与集成测试命令。
2. **V1 模块化单体架构深度导读**：[`docs/v1-architecture.md`](./docs/v1-architecture.md) — Clean Architecture 依赖方向、事务边界 `InTx` + `sqlc`、三大秒杀并发模式剖析、高发踩坑与 AI 代码审查哨兵。
3. **V1 压测打爆与瓶颈诊断报告**：[`docs/v1-loadtest-postmortem.md`](./docs/v1-loadtest-postmortem.md) — 联动项目一 `GoPulse` 实测 5 组压测数据、复现无锁超卖与行锁打满连接池 `503` 雪崩、结合 Prometheus `/metrics` 与 PostgreSQL 锁视图定因。
4. **架构决策记录（ADR）**：
   - [`docs/adr/001-modular-monolith-first.md`](./docs/adr/001-modular-monolith-first.md) — 为什么先做模块化单体再拆微服务？
   - [`docs/adr/002-pgx-sqlc-over-orm.md`](./docs/adr/002-pgx-sqlc-over-orm.md) — 为什么选 `pgx/v5 + sqlc` 而不是直接上 ORM？

---

## 3. 30 秒快速体验 FlashFlow V1（Windows PowerShell）

```powershell
# 1. 确保本机 Docker 核心底座（PostgreSQL 16 + Redis 7）已启动
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 2. 启动 FlashFlow V1（自动执行建表迁移与演示数据 Seed，监听 :8081）
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
$env:DB_MAX_CONNS="15"
$env:DB_QUERY_TIMEOUT="1500ms"
go run ./cmd/server

# 3. 另开终端，一键运行 GoPulse 五组对比压测脚本
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
powershell -ExecutionPolicy Bypass -File .\scripts\loadtest-v1.ps1
```
