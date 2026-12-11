# 00 — 总体架构设计、能力模型与技术栈选型

> 本文档是 `golangExpert` 的顶层架构蓝图，定义学习体系的设计哲学、能力跃迁路径、所有核心技术选型（含选型理由与 Trade-off 对比），以及面向本机 32GB 环境与零 MQ 学员的工程边界。

---

## 1. 架构目标与能力跃迁矩阵

本体系的终极目标，是让一名**有 3 年 JS/TS/Python 经验但后端和架构偏弱的工程师**，通过系统化自学完成四次认知跃迁：

| 跃迁阶段 | 核心角色定位 | 突破的核心壁垒 | 标志性产出能力 |
| :--- | :--- | :--- | :--- |
| **L1：语言与并发过关**<br/>（Stage 0–1） | 合格的 Go 开发者 | 打破单线程 Event Loop 惯性，建立**内存布局、值语义、多核真并发、Context 取消与 pprof 排障**直觉 | 能写出无数据竞态、无 Goroutine 泄漏、高吞吐的并发 Go 程序（`GoPulse`） |
| **L2：后端工程化成型**<br/>（Stage 2） | 独立后端工程师 | 补齐 HTTP 协议底层、PostgreSQL 事务/锁/索引、Redis 缓存体系、分层解耦架构 | 能从零设计和交付规范、可测试、可维护的生产级单体后端（`FlashFlow V1`） |
| **L3：分布式与高可用**<br/>（Stage 3） | 资深后端工程师 | 从零攻克消息队列（MQ）、最终一致性、gRPC 服务拆分、限流熔断与可观测性三位一体 | 能用压测定位瓶颈，并将单体平滑演进为抗高并发的分布式系统（`FlashFlow V2`） |
| **L4：AI 时代架构师**<br/>（Stage 4） | 全栈资深架构师 | 掌握多方案 Trade-off（`sqlc` vs `GORM`、Kafka vs 任务队列）、LLM 网关/流控/RAG/Agent 后端架构与 AI 代码质量治理 | 能独当一面设计并落地生产级 AI 应用后端底座，能做容量估算与 ADR 决策（`AetherGate`） |

---

## 2. 核心教学法架构（五大支柱）

为了确保**完全依靠仓库文档即可自学成功**，所有文档与项目围绕五大教学支柱构建：

1. **双语心智映射（Mental Model Bridge）**
   - 每个核心概念先从 TS/Python 已知机制出发，再切入 Go 的底层差异，避免用“死记硬背”学 Go。
   - 示例：
     - `TS Interface (结构化类型)` ↔ `Go Interface (隐式接口 + 运行时 iface/eface 动态派发)`
     - `JS Event Loop / Python asyncio (单线程协程)` ↔ `Go GMP 调度器 (M:N 多核抢占式并发)`
     - `Promise.race / AbortController` ↔ `context.Context + select`
     - `try / catch` ↔ `error 作为普通值显式传递与包装`
2. **演进式架构驱动（Evolutionary Architecture）**
   - 严禁一开始就强灌复杂架构。项目二明确分为 **V1（模块化单体）→ 压测打爆暴露真实故障 → V2（分布式高可用演进）**，让每一个中间件（Redis Lua、Redpanda MQ、Outbox、gRPC、Prometheus/Jaeger）的引入都有不可辩驳的量化理由。
3. **故障注入与排障实验（Break-it-to-Learn-it）**
   - 真正的资深架构师不是“没写过 Bug”，而是“线上出问题 10 分钟能定位”。体系内专门设计可复现的故障实验：Goroutine 泄漏、死锁、Slice 并发污染、超卖、慢 SQL 锁表、缓存击穿、MQ 重复消费。
4. **ADR 架构决策文化（Architecture Decision Records）**
   - 三个项目中每个重大选型都配有标准 ADR 文档（背景 → 备选方案 → 权衡对比 → 最终决定 → 演进触发条件），训练学员形成**“没有银弹，只有约束下的最优权衡”**的思维习惯。
5. **AI 时代工程治理（AI-Era Craftsmanship）**
   - 明确划分“让 AI 提效的样板区”与“人类必须手写/严审的架构红线区”，并在题库中提供**带有隐蔽生产级缺陷的“AI 风格 Go 代码”**，训练学员的 Code Review 与系统底线把控能力。

---

## 3. 核心技术栈选型与深度权衡说明

### 3.1 Web 框架：Stage 2 `net/http` 标准库 → 项目二/三 `Gin`
- **为什么分两步？**
  - Go 1.22+ 增强了标准库 `http.ServeMux`（支持方法匹配如 `GET /items/{id}` 和路径参数）。前端工程师习惯了 Express/Koa/FastAPI，若一上来直接用 `Gin`，很容易停留在调 `c.JSON()` 的黑盒层，不理解 `http.Handler` 接口的优雅、`http.ResponseWriter` 流式写入与 `Flusher`（SSE 核心）、以及 `http.Server` 的超时和优雅停机机制。
  - 摸透 `net/http` 后，项目二和项目三全面采用工业界占有率最高的 **Gin**，兼顾原理深度与工程主流。

### 3.2 数据访问层：项目二 `pgx/v5 + sqlc` vs 项目三 `GORM`（深度对比设计）
这是本课程刻意设计的**架构师级对照实验**：

| 维度 | 项目二 `FlashFlow`：`pgx/v5 + sqlc` | 项目三 `AetherGate`：`GORM`（`pgx` 驱动 + 原生 SQL 补充） |
| :--- | :--- | :--- |
| **核心理念** | SQL-First，编译期通过 SQL 生成强类型 Go 代码 | ORM-First，面向结构体的链式查询与模型映射 |
| **教学目的** | 逼迫学员直面真实 SQL、索引、`SELECT ... FOR UPDATE` 行锁、事务边界与执行计划，**打牢后端数据内功** | 掌握国内最主流 ORM 的工程化用法：如何把 GORM 隔离在 Repository 层防止模型污染领域层、规避 N+1 / 隐式零值更新 / Hook 失控陷阱 |
| **业务契合度** | 订单/秒杀场景 SQL 精简但对锁与性能极度敏感，`sqlc` 零反射开销、可控性拉满 | AI 平台包含多租户、API Key、路由策略、账单、知识库、任务状态等复杂表关系，适合展示 GORM 开发效率与复杂查询（`pgvector`）退回原生 SQL 的混合范式 |
| **配套产出** | 项目三中提供专项 ADR：《`pgx+sqlc` 与 `GORM` 生产选型深度复盘》 |

### 3.3 消息队列（MQ）：零基础学员的最终选型决策
针对学员**“消息队列知识完全为零”**且**本机 32GB 内存 + Docker** 的条件，最终决定采用 **“主消息引擎 + 轻量任务队列对比”** 的组合方案：

1. **主消息队列（Stage 3 & 项目二）：Redpanda + Redpanda Console + `twmb/franz-go`**
   - **为什么选 Kafka 生态，而不是 RabbitMQ？**
     - 在云原生与高并发互联网架构中，**Kafka 的分布式日志模型（Topic / Partition / Offset / Consumer Group / 顺序消费 / 消息回溯）** 是架构师必须吃透的核心范式，概念上也最适合延伸到高吞吐异步削峰与事件驱动架构。
   - **为什么本机用 Redpanda 替代原版 Apache Kafka？**
     - 原版 Kafka 依赖 JVM、配置繁琐（ZooKeeper 或 KRaft 集群配置对新手极不友好），容易把零基础学员劝退在“环境起不来”阶段。
     - **Redpanda 是 C++ 编写的单二进制容器，100% 兼容 Kafka 网络协议**，启动仅需几秒、内存占用极低，且自带官方 **Redpanda Console Web UI**——零 MQ 基础的学员打开浏览器就能亲眼看到 Topic 里的消息、Partition 分配、Consumer Group 的消费进度（Offset）和堆积（Lag），抽象概念瞬间可视化！
   - **为什么 Go 客户端选 `twmb/franz-go`？**
     - 纯 Go 实现（无 CGO 编译噩梦，Windows 本机开发丝滑）、完整支持 Kafka 协议与事务语义、API 设计现代清晰、社区公认的现代 Go Kafka 生产级首选。
2. **轻量级任务队列对比（Stage 4 & 项目三）：Redis-backed 任务队列（`asynq` / Redis Streams）**
   - 在项目三中处理 RAG 文档异步解析/切片/Embedding 时，引入基于 Redis 的轻量异步任务队列，与项目二的 Redpanda（Kafka）形成鲜明对比——让学员真正建立**“事件流引擎 vs 后台作业队列”**的架构选型判断力，而不会“手里拿着 Kafka 锤子看什么都是钉子”。

### 3.4 可观测性与基础设施（32GB 内存最优配置）
- **日志**：Go 标准库 `log/slog`（结构化 JSON 日志，自动注入 `trace_id` / `request_id`）。
- **指标（Metrics）**：Prometheus + Grafana（预置 Dashboard JSON，启动即看 QPS、RT 分位数、Goroutine 数、DB 连接池水位、Token 消耗）。
- **链路追踪（Tracing）**：OpenTelemetry Go SDK → Jaeger（可视化跨 HTTP → Gin → PostgreSQL → Redis → Redpanda → gRPC 全链路耗时）。
- **AI 向量检索**：直接复用 `pgvector/pgvector:pg16`（PostgreSQL 扩展），无需额外维护独立的 Milvus/Qdrant 集群，贴合 AI 时代中小团队及全栈架构师**“收敛技术栈复杂度（Just Use Postgres）”**的实战哲学。

---

## 4. 分阶段迭代交付蓝图（Milestones）

严格遵守“化整为零、逐个小任务三阶段闭环”的交付模式：

```mermaid
flowchart LR
    M0["M0: 治理与设计基座<br/>AGENTS + Design + Specs"] --> M1["M1: 语言与并发内核<br/>Stage 0-1 + GoPulse"]
    M1 --> M2["M2: 后端与分布式演进<br/>Infra + Stage 2-3 + FlashFlow V1/V2"]
    M2 --> M3["M3: AI 架构师闭环<br/>Stage 4 + AetherGate + 综合题库"]
    M3 --> M4["M4: V1.0 发版收口<br/>入口地图 + CI 回归 + Grafana + 端到端彩排"]
```

- **M0（已完成）**：落地治理规范、详细设计文档、交付 Specs 与标准模板，确保全局边界清晰、零歧义。
- **M1（已完成）**：交付 Stage 0、Stage 1（含 5 个 Mini-Labs 与 `pprof` 排障实验）及项目一 `01-gopulse`。
- **M2（已完成）**：交付 `infra/` 本机 Docker Compose 底座、Stage 2、Stage 3（含 7 个后端/分布式 Labs）及项目二 `02-flashflow`（V1 单体 → 压测报告 → V2 分布式演进）。
- **M3（已完成）**：交付 Stage 4（含 3 个 AI 架构 Labs）、项目三 `03-aethergate`（LLM Gateway + RAG + Agent 后端 + 内置 Mock LLM）及 `docs/99-labs-and-reviews/` 术语红线手册、7 大排障实验室、12 道 AI 代码审计题与架构师综合自测题库。
- **M4（V1.0 正式发版收口，详见 `specs/04-v1-release-polish-spec.md` 与 `PROGRESS.md`）**：完成根入口学习地图重构与全局 `.gitignore`、全仓 21 个 Go 模块一键回归脚本与 GitHub Actions CI 门禁、项目三 `AetherGate` Grafana 预置面板及 V1.0 全栈真机端到端彩排手册。
