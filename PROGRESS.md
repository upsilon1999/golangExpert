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

## Milestone 1：Stage 0 & Stage 1 自学文档 + 项目一 `GoPulse`（详见 `specs/01-stage-0-1-spec.md`）

- [x] `M1-T1` Stage 0：环境配置、Go 工具链与《TS/Python 工程师 Go 速通映射指南》
- [x] `M1-T2a` Stage 1A（上）：Go 零基础完整语法基石（包/变量/常量 `iota`/基础类型与转换/控制流、函数/闭包/`defer`/数组与结构体）+ 内存模型（值/指针/对齐/方法接收者）+ `lab00`
- [x] `M1-T2b` Stage 1A（下）：Slice 底层与共享污染、Map/String/UTF-8 机制、结构体组合/隐式接口/`nil` 接口陷阱、泛型与错误处理哲学 + `lab01`
- [ ] `M1-T3` Stage 1B：并发编程核心（GMP 对比 Event Loop、Channel 并发模式、`sync`、Context 全链路控制）+ Mini-Labs
- [ ] `M1-T4` Stage 1C：运行时与性能调优（逃逸分析、GC、`testing`/Benchmark/`-race`、`pprof`/`trace` 故障排查实验）+ 初始化《架构术语与 AI 红线速查手册》
- [ ] `M1-T5` 项目一 `01-gopulse`：完整代码、架构说明、ADR、性能对比实验与单元测试

---

## Milestone 2：Docker 底座 + Stage 2 & Stage 3 自学文档 + 项目二 `FlashFlow`（详见 `specs/02-stage-2-3-spec.md`）

- [ ] `M2-T1` `infra/` 本机 Docker Compose 分层编排（PostgreSQL+pgvector、Redis、Redpanda+Console、Prometheus/Grafana/Jaeger）及一键验证指南
- [ ] `M2-T2` Stage 2A：从 `net/http` 标准库源码到 Gin 中间件、优雅停机、Clean Architecture 分层与依赖注入
- [ ] `M2-T3` Stage 2B：PostgreSQL 深度实战（索引/事务/锁/连接池 + 百万级大表深分页与慢 SQL 优化）+ `pgx/v5 + sqlc` 实战 + Redis 缓存与鉴权 + 更新术语红线手册
- [ ] `M2-T4` 项目二 `02-flashflow`（V1 模块化单体）：完整实现 + 用 `GoPulse`/压测打爆系统的瓶颈复现报告
- [ ] `M2-T5` Stage 3A：消息队列零基础精讲（Redpanda/Kafka 原理、分区、消费者组、幂等、Outbox）+ gRPC 服务拆分
- [ ] `M2-T6` Stage 3B：高可用稳定性工程（限流、熔断、`singleflight`、退避重试）+ OpenTelemetry 可观测性实战与《接口变慢 10 分钟排障 SOP》+ 更新术语红线手册
- [ ] `M2-T7` 项目二 `02-flashflow`（V2 分布式演进版）：Redis+Lua、Redpanda 削峰、Outbox、gRPC 库存服务、完整观测面板与压测对比

---

## Milestone 3：Stage 4 自学文档 + 项目三 `AetherGate` + 架构师总评题库（详见 `specs/03-stage-4-spec.md`）

- [ ] `M3-T1` Stage 4A：GORM 生产级架构实践与深度对比 ADR（`GORM` vs `pgx+sqlc`）+ 轻量任务队列 vs Kafka 选型对比
- [ ] `M3-T2` Stage 4B：AI 时代后端核心架构（LLM Gateway、SSE 流式与背压、Token 限流计费、pgvector 混合 RAG、Agent 状态机）
- [ ] `M3-T3` 项目三 `03-aethergate`（阶段 A）：内置 Mock LLM Server + LLM 统一网关（多路由/Fallback/SSE/TPM 限流/计费）
- [ ] `M3-T4` 项目三 `03-aethergate`（阶段 B）：企业级 RAG 知识库引擎（异步切片队列 + `pgvector` RRF 混合召回）与 Agent 异步工作流引擎
- [ ] `M3-T5` `docs/99-labs-and-reviews/`：全阶段架构术语与 AI 红线手册定稿、7 大专项排障实验（含百万级大表慢接口）、AI 代码审计题库与架构师综合自测
