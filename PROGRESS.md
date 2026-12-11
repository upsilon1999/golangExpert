# PROGRESS.md — 分阶段迭代交付总看板

> 原则：每次小任务严格遵循 `AGENTS.md` 中的**三阶段闭环工作流**（1. 设计对齐 → 2. 落地验证 → 3. 自学视角强制自检），通过自检后在此更新状态。

状态图例：`[ ] 待开始` | `[/] 进行中` | `[x] 已完成并通过三阶段自检`

---

## Milestone 0：治理规范、总体详细设计与交付 Specs（已完成）

- [x] `M0-T1` 根目录治理与入口文档：`AGENTS.md`、`README.md`、`PROGRESS.md`
- [x] `M0-T2` 总体详细设计文档：`docs/design/00` ~ `03`（架构选型、全量课程大纲、三大项目架构、Docker 基础设施设计）
- [x] `M0-T3` 自学文档规范、阶段交付 Specs 与标准模板：`specs/00` ~ `03` 及 `specs/templates/*`
- [x] `M0-T4` M0 全量文档三阶段交叉自检（一致性、端口/技术栈统一、自学规范可执行性审计）

---

## Milestone 1：Stage 0 & Stage 1 自学文档 + 项目一 `GoPulse`（已完成，详见 `specs/01-stage-0-1-spec.md`）

- [x] `M1-T1` Stage 0：环境配置、Go 工具链与《TS/Python 工程师 Go 速通映射指南》
- [x] `M1-T2a` Stage 1A（上）：Go 零基础完整语法基石（包/变量/常量 `iota`/基础类型与转换/控制流、函数/闭包/`defer`/数组与结构体）+ 内存模型（值/指针/对齐/方法接收者）+ `lab00`
- [x] `M1-T2b` Stage 1A（下）：Slice 底层与共享污染、Map/String/UTF-8 机制、结构体组合/隐式接口/`nil` 接口陷阱、泛型与错误处理哲学 + `lab01`
- [x] `M1-T3a` Stage 1B（上）：并发起步与通信模型（进程/线程/协程扫盲、GMP 对比 Event Loop、Channel 基础与 `select`、四大并发模式）+ `lab02-worker-pool`
- [x] `M1-T3b` Stage 1B（下）：共享内存竞态与生命周期（多核 Data Race、`-race`、`sync` 全家桶、`errgroup`、`context.Context` 树形取消与防泄漏）+ `lab03-concurrent-lru`
- [x] `M1-T4` Stage 1C：测试与运行时调优（`testing`/Benchmark/Fuzz、逃逸分析与三色 GC、`pprof`/`trace` 故障排查实验 `lab04`）+ 初始化《架构术语与 AI 红线速查手册》
- [x] `M1-T5` 项目一 `01-gopulse`：完整代码、架构说明、ADR、性能对比实验与单元测试

---

## Milestone 2：Docker 底座 + Stage 2 & Stage 3 自学文档 + 项目二 `FlashFlow`（详见 `specs/02-stage-2-3-spec.md`）

- [x] `M2-T1` `infra/` 本机 Docker Compose 分层编排（PostgreSQL+pgvector、Redis、Redpanda+Console、Prometheus/Grafana/Jaeger）及零基础启停验证指南
- [x] `M2-T2` Stage 2A：从 `net/http` 标准库源码到 Gin 中间件、优雅停机、Clean Architecture 分层与依赖注入 + `lab01` / `lab01b`
- [x] `M2-T3a` Stage 2B（上）：PostgreSQL 零基础工程化（连接池/迁移/`pgx/v5 + sqlc`）与事务/MVCC/行锁/死锁实战 + `lab02-pg-lock-and-sqlc`
- [x] `M2-T3b` Stage 2B（下）：PostgreSQL 百万级大表索引与慢查询调优专项 + Redis 缓存架构与安全鉴权（拆分为 `04a`/`04b`）+ `lab03-pg-million-rows-and-redis` + 更新术语红线手册
- [x] `M2-T4` 项目二 `02-flashflow`（V1 模块化单体）：完整实现 + 用 `GoPulse`/压测打爆系统的瓶颈复现报告
- [x] `M2-T5a` Stage 3A（上）：消息队列零基础精讲（Redpanda/Kafka 模型、Partition/Offset/Consumer Group、可靠性/幂等/DLQ、`twmb/franz-go`）+ `lab01-redpanda-zero-to-one`
- [x] `M2-T5b` Stage 3A（下）：分布式一致性与锁（Redis+Lua 原子扣减、分布式锁、Transactional Outbox）+ gRPC/Protobuf 服务拆分 + `lab02-outbox-and-grpc`
- [x] `M2-T6` Stage 3B：高可用稳定性工程（限流/熔断/`singleflight`/退避重试/并发扇出）+ OpenTelemetry 可观测性与《接口变慢 10 分钟排障 SOP》+ `lab03-resilience-and-observability` + 更新术语红线手册
- [x] `M2-T7` 项目二 `02-flashflow`（V2 分布式演进版）：Redis+Lua、Redpanda 削峰、Outbox、gRPC 库存服务、完整观测面板与压测对比

---

## Milestone 3：Stage 4 自学文档 + 项目三 `AetherGate` + 架构师总评题库（详见 `specs/03-stage-4-spec.md`）

- [x] `M3-T1` Stage 4A：GORM 生产级架构实践与深度对比 ADR（`GORM` vs `pgx+sqlc`）+ 轻量任务队列（`asynq` / Redis Streams）vs Kafka 选型对比 + `lab01-gorm-and-task-queue`
- [x] `M3-T2a` Stage 4B（上）：LLM Gateway 流式背压与 Token 限流计费 + 企业级 RAG 与 `pgvector` 混合检索 + `lab02-llm-gateway-and-rag`架构
- [x] `M3-T2b` Stage 4B（下）：Agent 持久化异步状态机编排 + 架构师容量估算/ADR/AI 代码治理方法论 + `lab03-agent-state-machine-and-capacity` + 更新术语红线手册
- [x] `M3-T3` 项目三 `03-aethergate`（阶段 A）：内置 Mock LLM Server + LLM 统一网关（多路由/Fallback/SSE/TPM 限流/计费）
- [x] `M3-T4` 项目三 `03-aethergate`（阶段 B）：企业级 RAG 知识库引擎（异步切片队列 + `pgvector` RRF 混合召回）与 Agent 异步工作流引擎
- [x] `M3-T5a` `docs/99-labs-and-reviews/`（上）：全阶段架构术语与 AI 红线手册定稿（V1.0）+ 7 大专项排障实验室（含 `01a` 百万级大表慢接口深度解剖与 `troubleshooting-suite` 全套可运行验证套件）
- [x] `M3-T5b` `docs/99-labs-and-reviews/`（下）：12 道高仿真 AI 生成 Go 代码审计题精解（拆分为 `02` 上篇 + `02b` 下篇，配套零外部依赖可运行套件 `labs/ai-code-review-suite`）+ 架构师系统设计综合自测题库与 L1–L4 能力评估表（`03`）

---

## Milestone 4：V1.0 正式发版收口、全仓回归门禁与端到端彩排（已完成 — **V1.0 Released**，详见 `specs/04-v1-release-polish-spec.md`）

- [x] `M4-T1` 根入口 `README.md` 全课程学习地图重构 + 根目录 `.gitignore`（清理残留 `.exe`）+ `docs/design/` 过时状态标注同步
- [x] `M4-T2` 全仓 21 个 Go 模块一键回归脚本（`scripts/verify-all.ps1`）+ GitHub Actions CI 质量门禁（`.github/workflows/ci.yml`）+ 全仓模块实际回归验证
- [x] `M4-T3` 项目三 `AetherGate` Grafana 专属仪表盘预置（`infra/grafana/provisioning/dashboards/json/aethergate-ai-gateway.json`）+ 真实指标对齐核验
- [x] `M4-T4` V1.0 全栈真机 Docker 端到端彩排手册（`docs/99-labs-and-reviews/04-v1-release-e2e-playbook.md`）+ 全仓 V1.0 终审收口

---

> **🎉 V1.0 Released**：Milestone 0 ~ Milestone 4 全部任务已完成并通过三阶段初学者严格自检与全仓 21 模块 / 0 断链回归验收。可直接从 [`README.md`](./README.md) 开启学习，或按 [`docs/99-labs-and-reviews/04-v1-release-e2e-playbook.md`](./docs/99-labs-and-reviews/04-v1-release-e2e-playbook.md) 进行全栈真机端到端彩排。
