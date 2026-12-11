# AGENTS.md — `golangExpert` 项目协作与自学交付总纲

> 本文件是 `golangExpert` 仓库的最高协作规范。无论是 AI Agent 还是人类维护者，在本仓库内开展任何文档编写、实验设计、项目开发或重构任务时，都**必须严格遵守本规范**。

---

## 1. 项目定位与目标学员画像

`golangExpert` 是一套面向实战的 **Golang 自学体系与完整工程项目集**，目标是将学员从 **Go 零基础** 培养为 **AI 时代独当一面的全栈资深架构师**。

### 1.1 目标学员画像（写作时必须时刻代入此视角）
- **背景**：3 年前端开发经验，具备扎实的 **JavaScript / TypeScript / Python** 语法与工程基础。
- **优势**：理解静态类型（TS）、异步事件循环（JS Event Loop / Python asyncio）、HTTP/JSON、模块化与现代前端工程化。
- **短板**：
  - **Go 零基础**（不了解指针值语义、隐式接口、GMP 调度、Channel、Context 等 Go 特有心智）。
  - **后端基础薄弱**（缺少多核并发竞争实战、数据库索引/事务/锁调优、缓存一致性、网络底层、分布式系统容错经验）。
  - **消息队列（MQ）零基础**（从未接触过 Kafka/RabbitMQ/Redis Streams 等概念，必须从“为什么需要 MQ”零起点讲透）。
  - **架构能力偏弱**（缺少系统边界划分、技术选型权衡 Trade-off、容量评估、从单体演进到分布式的实战训练）。
- **本机环境**：Windows / Docker Desktop 可用，本机内存 **32GB**（具备充足资源运行完整的本地中间件与可观测性栈）。

### 1.2 核心教学原则（红线）
1. **自学第一原则**：本仓库不是“参考笔记”，而是**可独立自学的完整教材**。严禁假设学员“自己去百度/Google 补前置知识”。凡是超出 3 年前端常识的后端/并发/MQ/分布式术语，首次出现必须用直白语言 + 类比 + 图示讲清楚。
2. **迁移式教学，拒绝零基础废话**：不要花大篇幅解释什么是 `if/else` 或变量赋值；所有 Go 语法与机制优先通过 **TS / Python 心智对照** 切入，直击本质差异与思维转换。
3. **演进式架构，拒绝空中楼阁**：教架构不直接甩出过度设计的微服务模板，而是走 **“朴素实现 → 压测/故障暴露痛点 → ADR 权衡分析 → 重构演进 → 量化验证”** 的闭环。
4. **AI 时代架构师视角**：不仅教如何写 Go，更教 **“AI 擅长生成什么、人类架构师必须把控什么”**，在关键模块加入 **AI 生成代码审计（防并发坑/泄漏坑/长事务坑）** 与 **AI Native 后端架构（LLM Gateway / RAG / Agent）**。
5. **代码聚焦 Go 后端**：三个项目（含项目三 `AetherGate`）均聚焦 **Go 后端工程与架构深度**，不引入庞大的前端项目分散精力；接口测试通过 OpenAPI、curl/HTTP 脚本及必要时的极简单页调试器完成。

---

## 2. 权威技术栈与架构约定（单一真相源）

所有文档、Docker 编排与项目代码必须严格与下表保持一致，变更前须先更新 `docs/design/00-master-architecture.md`：

| 领域 | 选型方案 | 架构与教学定位 |
| :--- | :--- | :--- |
| **Go 版本** | Go 1.23+ | 使用标准库现代特性（Go 1.22+ `http.ServeMux` 路由、`log/slog`、`errors.Join`、泛型等） |
| **Web 框架** | Stage 2：`net/http` 标准库<br/>项目二 & 项目三：`Gin` | 先用标准库摸透 HTTP 底层与中间件洋葱模型，再用工业界主流 Gin 实战 |
| **关系型数据库** | PostgreSQL 16（镜像 `pgvector/pgvector:pg16`） | 工业界首选；统一引擎同时支撑关系事务、全文检索与 AI 向量检索 |
| **数据访问层** | 项目二：`pgx/v5 + sqlc`<br/>项目三：`GORM`（`pgvector` 查询辅以原生 SQL） | 刻意采用两种主流方案做深度对比：先用 `sqlc` 夯实 SQL/事务/锁内功，再用 `GORM` 掌握 ORM 生产级边界与避坑 |
| **缓存与状态** | Redis 7 + `go-redis/v9` | 缓存策略、Lua 原子预扣库存、分布式锁、RPM/TPM 限流 |
| **消息队列（MQ）** | **主队列**：Redpanda（100% 兼容 Kafka 协议）+ Redpanda Console + `twmb/franz-go`<br/>**轻量任务队列对比**：Redis-backed 任务队列（`asynq` / Redis Streams） | 对零 MQ 学员最友好：单容器无 ZooKeeper 负担，自带可视化 Console 直观观察 Topic/Partition/Offset/Consumer Lag；同时对比事件流 vs 任务队列的选型边界 |
| **RPC 框架** | gRPC + Protobuf | 项目二 V2 拆分服务间高性能强契约通信、拦截器与超时传递 |
| **可观测性** | OpenTelemetry + Prometheus + Grafana + Jaeger | 本地 32G 内存可流畅运行完整三位一体观测栈，杜绝靠 `fmt.Println` 排障 |
| **压测与工具** | `GoPulse`（自研项目一）+ `k6` + `pprof` + `go tool trace` + `golangci-lint` | 用自己写的压测工具配合工业界工具验证架构演进收益 |

---

## 3. 强制执行：每次小任务的“三阶段闭环工作流”

由于本仓库体量极大，严禁一次性生成大量浅尝辄止的内容。项目按 **Milestone → 小任务（Micro-Task）** 迭代推进。**每一个小任务（哪怕只写 1 篇文档或 1 个小模块）都必须严格执行以下三个阶段，缺一不可：**

```mermaid
flowchart LR
    P1["阶段一：深度分析与拆解规划<br/>Analyze Complexity & Plan Splits/Demos"] --> P2["阶段二：高质量落地与工程验证<br/>Execute & Verify"]
    P2 --> P3["阶段三：初学者严格自检与迭代返工<br/>Strict Beginner Audit"]
    P3 -- "过于简略 / 理解断层 / Demo不足<br/>（必须持续优化返工）" --> P2
    P3 -- "严格标准全部达标" --> Done["更新 PROGRESS.md 并交付"]
```

### 阶段一：任务前置深度分析与拆解规划（动手前必做）
1. **规格对齐**：阅读 `PROGRESS.md` 与当前 Milestone 对应的 `specs/0x-*.md`，明确本小任务的边界、基础产出清单、前置依赖，并核对端口、包名、目录路径、技术选型与 `docs/design/` 是否一致。
2. **复杂度识别与深化分析（核心必做）**：
   - 在动笔之前，先站在**“零 Go + 后端/MQ 零基础的 3 年前端初学者”**视角，逐一盘点本小任务涉及的所有知识点，明确筛选出**哪些知识点抽象度高、前置链路长、极易理解卡壳，必须做深化讲解**（例如：内存逃逸、Slice 共享底层数组、GMP 调度、Channel 阻塞与死锁、MVCC/行锁、Redpanda 分区与消费者组、Transactional Outbox、SSE 背压等）。
3. **动态拆文档与配套 Demo 授权（拒绝“一锅炖”简略大纲）**：
   - 对于识别出的复杂知识点，**严禁为了凑单篇结构而压缩篇幅、浅尝辄止**！
   - **明确允许并鼓励将复杂主题拆分为多个递进子文档**（例如 `05a-xxx-basics.md` + `05b-xxx-deep-dive.md`，或拆成独立的专题文档，并在前后文档中维护清晰阅读顺序链接），把原理、推导过程、反例一步步讲透。
   - **必须为每个复杂知识点设计并配套合适、可直接运行验证的最小 Demo / Mini-Lab**（让学员跑一行命令就能亲眼看到“内存共享污染 / 并发竞态报错 / 死锁 / 慢查询耗时”现象），再用代码现象反推底层原理。
4. **教学要素前置规划**：提前定好每个知识点的 **TS/Python 心智锚点**、**原理/时序 Mermaid 图**、**AI 代码踩坑哨兵**与**思考练习题**。

### 阶段二：高质量落地与工程验证（执行期）
1. **写文档时**：严格套用 `specs/00-self-study-doc-spec.md` 与 `specs/templates/` 模板。禁止写提纲式、干瘪的清单文，禁止用三五句话一带而过核心机制；必须有来龙去脉、完整推导、逐行解释的可运行 Demo 和排坑指南。
2. **写代码与 Demo 时**：
   - 遵循 Go 惯用法（Idiomatic Go）：显式错误处理、Context 首参传递、优雅资源释放、避免包循环依赖。
   - 所有 Demo、Mini-Lab 与项目代码必须具备完整可运行验证：执行 `go vet ./...`、`go test -race ./...`（可直接使用根目录一键脚本 `.\scripts\verify-all.ps1 -Filter <模块关键字>` 做定向回归，或在里程碑收口/文档改动后运行 `.\scripts\verify-all.ps1` 执行全仓 21 个 Go 模块 + 全仓 Markdown 相对链接断链扫描；无 GCC/CGO 环境可附加 `-SkipRace`），并在涉及 Docker 中间件时实际启动验证核心路径（Windows 环境下注意路径与 PowerShell 兼容）。
   - 严禁留有“TODO 占位核心逻辑”或无法编译的代码片段。

### 阶段三：初学者严格自检与迭代优化闭环（交付前硬门槛）
完成初稿编写后，**绝对禁止直接宣布完成**！必须完全切换为**“零 Go + 后端/MQ 零基础的严格初学者视角”**，对照 `specs/templates/task-self-check-template.md` 逐篇、逐节执行高标准审计：

1. **两大灵魂拷问（一票否决红线）**：
   > - **拷问 A（独立可学性）**：仅凭本次创作的文档 + 本仓库已落地的前置文档（不依赖外部搜索、不依赖读者脑补猜测），一名初学者能否真正独立学懂对应知识点，并按步骤跑通所有 Demo？
   > - **拷问 B（深度充足性）**：是否存在知识点讲解**过于简略、跳步、只给结论不讲为什么、缺少合适 Demo 或图示支撑**的情况？
2. **八维严格核查清单（G1–G8）**：
   - [ ] **G1 独立可学性（一票否决）**：零基础初学者仅凭文档即可完成“看懂 → 跑通 → 理解”闭环。
   - [ ] **G2 零隐性前置术语（一票否决）**：文档中是否突然冒出未解释的底层术语（如 MVCC、WAL、Offset、GMP、逃逸、背压等）？若有，必须当场补充通俗定义+类比或指向已存在的前置章节链接。
   - [ ] **G3 心智衔接有效**：是否站在 TS/Python 工程师视角说明了“为什么 Go 要这样设计”以及“前端思维迁移过来最容易踩什么坑”？
   - [ ] **G4 原理透彻与图解清晰**：关键抽象机制是否配有清晰的 Mermaid 图或内存/数据结构图，而非纯大段抽象文字？
   - [ ] **G5 可执行性与跨平台验证（一票否决）**：文档内所有命令（兼容 Windows PowerShell）、代码片段、配套 Demo、Docker 命令、文件路径是否真实存在且可执行并通过验证？
   - [ ] **G6 架构思维与 AI 红线落地**：是否讲清了 `Why`（选型权衡 Trade-off）以及 AI 生成此类代码的典型隐蔽坑点？阶段收官任务是否已更新 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`？
   - [ ] **G7 自测闭环与全局一致性**：是否包含思考题/练习/排障任务及参考思路？目录链接、拆分子文档导航、端口号、版本、术语命名是否与 `docs/design/`、`specs/` 100% 一致？
   - [ ] **G8 深度充足、严禁过于简略（一票否决）**：阶段一识别出的所有复杂知识点是否都完成了深化展开（必要时已拆分子文档）并配备了直观可运行的 Demo？全文是否存在“提纲化/蜻蜓点水/结论跳步”现象？
3. **持续返工优化与留痕机制（严禁走过场）**：
   - **不满足就继续优化创作**：只要 G1–G8 中任意一项未达标（特别是发现某节讲解偏简略、初学者可能卡壳、缺少合适 Demo），**必须立刻返回阶段二补写深化内容、拆分文档或补充可运行 Demo，然后再次执行阶段三自检**，可进行多轮迭代，直到全部达标为止。
   - **真实留痕交付**：全部达标后，更新 `PROGRESS.md` 的完成状态，并在回复用户时**显式附上本次小任务的《三阶段分析与自检报告》**（须明确写明：阶段一识别的复杂点与拆分/Demo 方案 + 阶段三发现的不足及优化修补内容）。

---

## 4. 仓库目录所有权与结构约定

```text
golangExpert/
├── .github/workflows/ci.yml      # GitHub Actions 质量门禁（全仓 Go 模块 vet/race 测试 + Markdown 断链检查）
├── AGENTS.md                     # 本文件：AI/人工协作总纲与三阶段自检铁律
├── README.md                     # 学员总入口：学习地图、环境准备、使用指南
├── PROGRESS.md                   # 迭代交付总进度看板（每个小任务完成后必须更新）
├── scripts/
│   └── verify-all.ps1            # Windows PowerShell 5.1+ 全仓 21 模块与 Markdown 断链一键回归脚本
├── docs/
│   ├── design/                   # 总体架构设计文档（M0 阶段交付，全局单一真相源）
│   ├── 00-onboarding/            # Stage 0：环境搭建、Go 工具链、TS/Python→Go 速通
│   ├── 01-go-internals/          # Stage 1：Go 语言本质、并发编程、运行时调优 + Mini-Labs
│   ├── 02-backend-engineering/   # Stage 2：net/http、PostgreSQL、Redis、Clean Architecture
│   ├── 03-distributed-arch/      # Stage 3：gRPC、MQ(Redpanda)、分布式一致性、高可用、可观测性
│   ├── 04-ai-era-architecture/   # Stage 4：LLM Gateway、RAG、Agent 编排、架构师方法论
│   └── 99-labs-and-reviews/      # 专项故障排查实验、AI 生成代码审计题库、架构师综合自测
├── specs/
│   ├── 00-self-study-doc-spec.md # 自学文档编写标准与验收评分细则
│   ├── 01-stage-0-1-spec.md      # M1 交付规格：Stage 0 + Stage 1 + 项目一 GoPulse
│   ├── 02-stage-2-3-spec.md      # M2 交付规格：Stage 2 + Stage 3 + 项目二 FlashFlow
│   ├── 03-stage-4-spec.md        # M3 交付规格：Stage 4 + 项目三 AetherGate + 综合题库
│   ├── 04-v1-release-polish-spec.md # M4 交付规格：V1.0 正式发版收口、全仓自动化回归与端到端彩排
│   └── templates/                # 标准模板（知识文档、ADR、实验手册、任务自检单）
├── infra/                        # 本机 Docker Compose 编排与中间件配置（Prometheus/Grafana/SQL 初始化等）
└── projects/
    ├── 01-gopulse/               # 项目一：高并发 HTTP 压测与健康巡检引擎
    ├── 02-flashflow/             # 项目二：演进式高并发秒杀与订单系统（v1-monolith / v2-distributed）
    └── 03-aethergate/            # 项目三：AI 网关 + RAG 知识库 + Agent 异步编排后端
```

---

## 5. 文档与代码风格底线

- **语言**：所有自学文档、注释解释性段落、ADR 使用**清晰、精准的中文**；专业术语首次出现采用 `中文（English Term）` 格式（如 `逃逸分析（Escape Analysis）`、`消费者组（Consumer Group）`）。
- **图示**：优先使用 Mermaid（`flowchart`、`sequenceDiagram`、`stateDiagram-v2`、`erDiagram`），避免纯大段文字堆砌抽象并发或网络流程。
- **跨平台友好**：学员主环境为 Windows（PowerShell）+ Docker Desktop。所有命令行指令若存在 Bash 与 PowerShell 差异（如环境变量设置、`curl` 别名问题），必须给出清晰提示或统一使用跨平台 Go / Docker 命令。
- **文档长度与密度**：严禁水字数，严禁写“略”“读者自行了解”“见官方文档”来敷衍核心难点；每一个难点都必须讲透原理并给出最小可复现示例。
- **严禁越步交付**：当前处于哪个 Milestone，就严格按该 Milestone 的 Spec 逐个小任务推进，每个小任务完成后等待用户确认或按约定节奏推进下一项。
