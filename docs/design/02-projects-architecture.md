# 02 — 三大核心项目架构详细设计

> 本设计文档定义三个递进式项目的**系统边界、架构演进路径、核心目录结构、数据模型概要、关键时序流及 ADR 清单**。所有三个项目均聚焦 **Go 后端深度**，不引入冗余前端工程。

---

## 项目一：`01-gopulse` — 高并发 HTTP 压测与站点健康巡检引擎

### 1.1 项目定位与边界
- **对应阶段**：Stage 1 结业验收（纯 Go 标准库为主，零数据库依赖）。
- **核心目标**：夯实 Go 并发模型、内存控制、优雅退出、测试与性能调优（`pprof` / `-race`）肌肉记忆。
- **使用方式**：命令行工具（CLI），且在 Stage 2–3 中会直接拿它来压测项目二 `FlashFlow`，实现前后联动。

### 1.2 核心架构图

```mermaid
flowchart LR
    CLI["CLI 参数解析<br/>(并发数/总数/QPS/超时)"] --> Runner["Orchestrator 调度器<br/>(Context + Signal 监听)"]
    Runner --> Limiter["令牌桶限速器<br/>(Rate Limiter)"]
    Limiter --> Jobs[("Job Channel")]
    Jobs --> Pool["Worker Pool<br/>(N 个 Goroutine + 复用 http.Client)"]
    Pool --> Target["目标 HTTP 服务"]
    Pool --> Results[("Result Channel<br/>sync.Pool 复用结构体")]
    Results --> Agg["Metrics Aggregator<br/>(原子计数 + P50/P95/P99 直方图)"]
    Agg --> Report["终端/JSON 报告输出<br/>+ 可选 pprof 端口"]
```

### 1.3 模块划分
```text
projects/01-gopulse/
├── cmd/gopulse/main.go        # 入口、flag 解析、SIGINT/SIGTERM 监听、可选 pprof 端点
├── internal/
│   ├── engine/                # 调度器、Worker Pool、Context 取消编排
│   ├── limiter/               # 纯手写轻量级令牌桶限速器（训练并发原语）
│   ├── client/                # 调优过的 http.Transport 连接池（MaxIdleConnsPerHost 等）
│   ├── metrics/               # 并发安全统计、延迟分位数（P50/P90/P95/P99）、状态码分布
│   ├── monitor/               # 周期健康巡检模式（持续探活 + 连续失败阈值告警）
│   └── report/                # 终端表格 / JSON 报告格式化输出
├── docs/
│   ├── architecture.md        # 项目架构与并发数据流详解
│   └── adr/                   # ADR-001: 连接池调优与对象复用权衡
└── go.mod
```

### 1.4 必练架构与排障点
- **对比实验**：开启/关闭 `http.Transport` 连接池复用、是否读取并关闭 `resp.Body`、是否使用 `sync.Pool` 复用统计对象的压测内存与吞吐对比。
- **强制验收**：`go test -race ./...` 全通过；Ctrl+C 中断时正在执行的请求能按 Context 优雅收尾并输出已完成部分的统计报告，零 Goroutine 泄漏。

---

## 项目二：`02-flashflow` — 演进式高并发秒杀与订单履约系统

### 2.1 项目定位与演进设计
- **对应阶段**：Stage 2（V1 单体）→ Stage 3（V2 高并发分布式）。
- **核心技术栈**：**Gin** + **`pgx/v5 + sqlc`** + PostgreSQL 16 + Redis 7 + **Redpanda (Kafka)** + `twmb/franz-go` + gRPC + OpenTelemetry + Prometheus + Grafana + Jaeger。
- **双版本目录共存**：`v1-monolith/` 与 `v2-distributed/` 独立完整可运行，方便学员直接对比代码差异和压测指标。

### 2.2 V1 → V2 演进全景对比

```mermaid
flowchart TD
    subgraph V1["V1: 模块化单体（Stage 2）"]
        C1["压测流量"] --> G1["Gin 单体 API<br/>(Handler→Service→Repo)"]
        G1 --> PG1[("PostgreSQL<br/>同步事务扣库存+建单")]
    end

    subgraph V2["V2: 高并发分布式演进（Stage 3）"]
        C2["压测流量"] --> GW["Order API Service (Gin)<br/>限流 + 熔断 + 鉴权 + OTel"]
        GW --> R2[("Redis 7<br/>Lua 原子预扣库存 + singleflight 读缓存")]
        GW --> PG2[("PostgreSQL<br/>订单表 + Outbox 表同事务写入")]
        PG2 --> Relay["Outbox Relay Worker"]
        Relay --> MQ[("Redpanda (Kafka)<br/>order.created Topic")]
        MQ --> Consumer["Order Consumer<br/>幂等去重 + 异步履约"]
        Consumer -- "gRPC + 超时传递" --> Inv["Inventory gRPC Service<br/>最终库存核销"]
        Inv --> PG2
    end
```

### 2.3 核心数据模型概要（`pgx/v5 + sqlc` 管理）
- `users`：用户认证与角色（JWT + RBAC）
- `products` & `inventory`：商品详情与库存表（含 `version` 乐观锁字段 / `available_stock` / `reserved_stock`）
- `orders`：订单表（带全局唯一 `idempotency_key` 防重复下单、订单状态机）
- `outbox_events`（V2）：本地消息表（`id`, `aggregate_id`, `topic`, `payload`, `status`, `retry_count`, `created_at`），与业务表同处一个 PostgreSQL 事务，彻底解决双写不一致。
- `consumed_events`（V2）：消费者幂等去重表（唯一索引 `event_id`），保证 Redpanda At-least-once 投递下的精确一次业务效果。

### 2.4 关键演进路径与 ADR 清单
1. **V1 压测诊断**：先用 `GoPulse` 对 V1 打高并发秒杀请求，复现并量化记录：① 未加锁时的库存超卖；② 加行锁 `FOR UPDATE` 后的数据库连接池打满与 RT 飙升。
2. **V2 逐层破局**：
   - 读热点：`Cache-Aside + singleflight` 防止缓存击穿；
   - 写热点：Redis Lua 脚本原子完成“查重 + 扣库存 + 记录资格”；
   - 异步削峰与一致性：本地事务写 `orders` + `outbox_events`，Relay 投递到 Redpanda，Consumer 幂等消费后通过 **gRPC** 通知独立库存服务核销；
   - 稳定性与可观测：Gin 与 gRPC 双向接入限流器、熔断器、Prometheus 指标与 Jaeger 分布式 Trace。
3. **配套 ADR**：
   - `ADR-001`：为什么先做模块化单体再拆分？
   - `ADR-002`：为什么选 `pgx/v5 + sqlc` 而不是直接上 ORM？
   - `ADR-003`：为什么引入 Transactional Outbox 而不是在 Service 里直接发 Kafka？
   - `ADR-004`：服务间拆分选择 gRPC 的边界与契约演化规范。

---

## 项目三：`03-aethergate` — 生产级 AI 网关 + 企业级 RAG + Agent 异步后端底座

### 3.1 项目定位与边界
- **对应阶段**：Stage 4（AI 时代全栈资深架构师旗舰项目）。
- **范围边界**：**纯聚焦 Go 后端架构**，提供完整 OpenAPI 文档、可一键执行的 HTTP/SSE 测试脚本（兼顾 PowerShell），以及内置 **Mock LLM Server**（零 API Key 成本即可完整运行、模拟流式吐字与故障降级；配置环境变量后无缝切换真实 OpenAI / DeepSeek / 本地 Ollama）。
- **核心技术栈**：**Gin** + **GORM**（`pgvector` 检索辅以原生 SQL）+ PostgreSQL 16 (`pgvector`) + Redis 7 + 轻量异步任务队列（`asynq` / Redis）+ OpenTelemetry。

### 3.2 核心架构图（三大子系统协同）

```mermaid
flowchart TD
    Client["客户端 / API 调用方 / 测试脚本"] --> API["AetherGate API (Gin)<br/>API Key 鉴权 + RPM/TPM 限流 + OTel"]

    subgraph Sub1["子系统 1：LLM 统一网关"]
        API --> Router["模型路由器<br/>权重负载均衡 + Fallback 降级"]
        Router --> Stream["SSE 流式代理<br/>Flusher 背压 + Context 断连止损"]
        Stream --> Upstream["上游 Provider<br/>(内置 Mock LLM / OpenAI / Ollama)"]
        Stream -. "流结束后异步事件" .-> Billing["Token 计数与异步计费账本"]
    end

    subgraph Sub2["子系统 2：企业级 RAG 知识库"]
        API --> Ingest["文档上传入口"]
        Ingest --> Queue[("Redis 异步作业队列")]
        Queue --> Worker["切片 & Embedding Worker"]
        Worker --> PGV[("PostgreSQL + pgvector<br/>向量索引 + tsvector 全文索引")]
        API --> Search["混合检索引擎<br/>(Vector + Full-Text RRF 融合)"]
        Search --> PGV
    end

    subgraph Sub3["子系统 3：Agent 异步工作流引擎"]
        API --> AgentAPI["创建异步 Agent Run"]
        AgentAPI --> Queue
        Queue --> AgentWorker["Agent 状态机执行器<br/>(Step 上限 + 超时熔断 + Tool Registry)"]
        AgentWorker --> Router
        AgentWorker --> Search
        AgentWorker --> PGV
    end
```

### 3.3 核心模块与目录规划
```text
projects/03-aethergate/
├── cmd/
│   ├── server/main.go         # AetherGate 主 API 服务
│   ├── worker/main.go         # 异步任务消费进程（RAG 入库 + Agent 执行 + 计费落库）
│   └── mockllm/main.go        # 内置 Mock LLM & Embedding Server（支持 SSE、延迟注入、429/500 故障模拟）
├── internal/
│   ├── domain/                # 纯领域实体与接口（严禁引入 GORM tag 污染核心领域）
│   ├── repository/gormrepo/   # GORM 仓储实现 + pgvector 原生混合检索 SQL
│   ├── gateway/               # Provider 适配器、路由器、Fallback、SSE 流式转发与 Token 估算
│   ├── ratelimit/             # 基于 Redis Lua 的 RPM + TPM（Token 级）双维度限流
│   ├── rag/                   # 文档解析、切片（Chunker）、Embedding 客户端、RRF 混合重排
│   ├── agent/                 # 状态机引擎、内置安全 Tool Registry（知识库检索/计算器/HTTP 查天气等）
│   └── transport/http/        # Gin 路由、OpenAI 兼容接口（/v1/chat/completions）、管理与 RAG/Agent API
├── api/                       # OpenAPI 3.0 规范 + PowerShell/curl 一键测试脚本
├── docs/
│   ├── architecture.md
│   └── adr/                   # ADR-001 (GORM vs sqlc), ADR-002 (任务队列 vs Kafka), ADR-003 (pgvector 选型)
└── go.mod
```

### 3.4 关键时序与难点拆解
1. **SSE 流式代理与断连止损**：上游以 `text/event-stream` 逐 Chunk 返回；AetherGate 透传给客户端并调用 `http.Flusher`；若客户端中途关闭连接，`r.Context().Done()` 立刻触发取消上游请求，避免白烧上游 Token 费用，同时对已传输的 Token 完成准确记账。
2. **混合 RAG（RRF 融合）**：同时执行 `pgvector` 余弦距离召回与 PostgreSQL `tsvector` 全文检索，用 Reciprocal Rank Fusion 公式融合排序，解决纯向量检索对专有名词/型号/代码片段召回差的问题。
3. **Agent 长任务状态机**：支持 `PENDING → RUNNING → WAITING_TOOL → COMPLETED / FAILED / TIMEOUT` 持久化步进记录，客户端可通过 SSE 订阅执行步骤进度，单步失败支持策略重试且受最大步数（`max_steps`）和总预算（`max_tokens`）硬限制。
