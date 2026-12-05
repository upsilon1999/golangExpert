# 03 — Milestone 3 交付规格（Stage 4 + 项目三 `AetherGate` + 综合排障与审计题库）

> **阶段目标**：完成从“资深 Go 后端”向“AI 时代全栈资深架构师”的最终跃迁。深度对比 `GORM` vs `pgx+sqlc` 与“轻量作业队列 vs Kafka 事件流”，攻克 LLM Gateway 流式背压与 Token 限流计费、`pgvector` 混合 RAG、Agent 异步状态机，并以专项排障实验室和 AI 代码审计题库收官。

---

## 任务拆解清单（共 5 个小任务，逐个按三阶段闭环交付）

### `M3-T1`：Stage 4A — GORM 生产级架构实践（对比 `sqlc`）+ 任务队列选型（对比 Kafka）
- **产出文件**：
  - `docs/04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md`
  - `docs/04-ai-era-architecture/02-task-queue-vs-event-stream.md`
- **必覆盖核心点**：
  - 如何在 Clean Architecture 中隔离 GORM 模型与领域模型；GORM 生产 6 大坑（零值更新、N+1、无 Context 传递、静默错误、滥用 AutoMigrate、Hook 隐藏副作用）。
  - 结合项目二经验，输出详尽的 **`pgx+sqlc` vs `GORM` 决策矩阵**。
  - 基于 Redis 的异步作业队列（`asynq` / Redis Streams）核心机制，以及与 Redpanda/Kafka 的架构选型对照表。
- **验收门禁**：学员能清晰说出什么业务选 `sqlc`、什么业务选 `GORM`，以及什么场景用 Redis 任务队列、什么场景必须上 Kafka/Redpanda。

### `M3-T2`：Stage 4B — AI 时代后端架构（LLM Gateway、RAG、Agent）与架构师方法论
- **产出文件**：
  - `docs/04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md`
  - `docs/04-ai-era-architecture/04-rag-pgvector-and-agent-workflows.md`
  - `docs/04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md`
  - 增量更新 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`（追加 Stage 4 AI Native 后端与架构师治理术语 + 完整 AI 约束红线总表）
- **必覆盖核心点**：
  - OpenAI 协议代理、SSE 协议格式与 `http.Flusher` 流控、客户端断连时的 Context 上游取消止损、多上游权重路由与 Fallback、RPM + TPM 分布式限流与流式异步计费。
  - 文档切片策略、Embedding 流水线、`pgvector` HNSW 索引原理、Vector + `tsvector` 混合检索 RRF 融合公式详解。
  - Agent Tool Calling 编排契约、最大步数/超时/Token 预算熔断、持久化异步状态机设计。
  - 容量估算实战方法、ADR 写作框架、AI 时代 Spec-Driven 开发与 Go 代码审查清单。
- **验收门禁**：零 AI 后端经验的前端工程师仅凭文档就能理解 SSE 服务端背压、向量检索原理、RRF 融合与 Agent 状态机设计。

### `M3-T3`：项目三阶段 A — `projects/03-aethergate`（Mock LLM + LLM Gateway 核心）
- **产出文件**：
  - `projects/03-aethergate/` 项目骨架、数据库迁移、GORM 仓储层（严格隔离领域模型）
  - `projects/03-aethergate/cmd/mockllm/`（监听 `:8084`，支持模拟 OpenAI Chat Completions 流式 SSE、Embeddings、人工延迟与 429/500 故障注入）
  - `projects/03-aethergate/cmd/server/`（监听 `:8083`，API Key 鉴权、多 Provider 路由与 Fallback、SSE 流式转发与断连取消、Redis RPM/TPM 限流、异步计费账本）
  - `projects/03-aethergate/api/`（OpenAPI 规范 + Windows PowerShell / `curl.exe` 一键流式测试脚本）
- **验收门禁**：不依赖外部付费 API Key，用内置 `mockllm` 即可完整跑通流式对话、故障自动切换备用上游、限流触发 429 与计费入库，且配置真实 API Key / Ollama BaseURL 可无缝切换。

### `M3-T4`：项目三阶段 B — `projects/03-aethergate`（RAG 知识库引擎 + Agent 异步工作流 + ADRs）
- **产出文件**：
  - `projects/03-aethergate/cmd/worker/`（异步作业 Worker：RAG 文档切片/向量化入库 + Agent 状态机执行）
  - `projects/03-aethergate/internal/rag/`（切片器、Embedding 客户端、`pgvector` + 全文检索 RRF 混合召回）
  - `projects/03-aethergate/internal/agent/`（持久化状态机、内置安全工具集、步数/预算熔断、SSE 进度订阅接口）
  - `projects/03-aethergate/docs/architecture.md`
  - `projects/03-aethergate/docs/adr/`：`001-gorm-vs-sqlc-retrospective.md`、`002-redis-task-queue-vs-redpanda.md`、`003-pgvector-hybrid-rag.md`
- **验收门禁**：文档上传 → 异步入库 → 混合召回 → Agent 自动调用知识库工具回答问题并支持进度追踪全链路打通；`go vet ./...` 与 `go test -race ./...` 全部通过。

### `M3-T5`：专项排障实验室、AI 代码审计题库与架构师综合自测
- **产出文件**：
  - 终审定稿 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`（贯通 Stage 1–4 的全量架构术语字典 & AI 提示词红线手册）
  - `docs/99-labs-and-reviews/01-troubleshooting-labs.md`（7 大经典线上故障复现与排障步骤，含专项**「百万级大表慢接口系统诊断：深分页 + 覆盖索引 + N+1 + `pg_stat_statements` + 10 分钟排障 SOP」**）
  - `docs/99-labs-and-reviews/02-ai-generated-go-code-reviews.md`（12 道高仿真 AI 生成 Go 代码审计题 + 深度解析，覆盖并发、泄漏、事务、大表查询、安全红线）
  - `docs/99-labs-and-reviews/03-senior-architect-self-assessment.md`（架构师系统设计综合题库与能力评估表）
- **验收门禁**：每道排障与审计题均包含“问题现象/代码 → 常见误判 → 根因剖析 → 生产级修复方案 → 架构防御原则”，形成完整的能力闭环验收。
