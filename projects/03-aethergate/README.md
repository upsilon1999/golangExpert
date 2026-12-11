# 项目三：`AetherGate` — 生产级 AI 统一网关、企业级混合 RAG 与 Agent 持久化后端底座

> **所属阶段**：Stage 4 旗舰实战项目（**阶段 A `M3-T3` + 阶段 B `M3-T4` 全量交付版**）  
> **架构与 ADR 深度文档**：
> - [AetherGate 全景架构设计文档（三子系统拓扑 / ER 图 / 时序与状态机 / AI 审阅哨兵）](./docs/architecture.md)
> - [ADR-001：`GORM`（+ 原生 SQL 逃生舱）vs `pgx/v5 + sqlc` 跨项目实战复盘](./docs/adr/001-gorm-vs-sqlc-retrospective.md)
> - [ADR-002：为什么选择 Redis 异步作业队列而非直接复用 Redpanda（Kafka）](./docs/adr/002-redis-task-queue-vs-redpanda.md)
> - [ADR-003：为什么采用 `pgvector` + `tsvector` RRF 混合检索而非独立向量数据库](./docs/adr/003-pgvector-hybrid-rag.md)  
> **前置阅读**：
> - [01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度选型](../../docs/04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md)
> - [02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型](../../docs/04-ai-era-architecture/02-task-queue-vs-event-stream.md)
> - [03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费](../../docs/04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md)
> - [04a — 企业级 RAG 流水线、Embedding 向量直觉与 `pgvector` RRF 混合检索](../../docs/04-ai-era-architecture/04a-rag-and-pgvector-hybrid-search.md)
> - [04b — Agent 异步工作流编排、持久化状态机与预算熔断](../../docs/04-ai-era-architecture/04b-agent-workflows-and-state-machine.md)

---

## 1. 系统边界与端口规划（严格对齐全局设计）

| 进程 / 组件 | 监听地址 | 核心职责 |
| :--- | :--- | :--- |
| **`aethergate-server`** (`cmd/server`) | `http://127.0.0.1:8083` | 统一 API 网关（OpenAI 兼容接口 + RAG 上传/RRF 混合检索 + Agent 异步提交/SSE 进度流 + Admin 控制面 + `/metrics`） |
| **`aethergate-worker`** (`cmd/worker`) | `http://127.0.0.1:8086` | 异步重活 Worker 进程（消费 Redis Streams 加权队列：RAG 文档切片/批量 Embedding 入库 + Agent 持久化状态机执行 + 过期租约巡检恢复 + `/metrics`） |
| **`aethergate-mockllm`** (`cmd/mockllm`) | `http://127.0.0.1:8084` | 内置双通道 Mock LLM & Embedding Server（支持 `/primary` + `/backup` 故障注入、断连止损统计、384 维确定性 Embedding 与 ReAct Tool Calling 模拟） |
| **PostgreSQL 16 (`pgvector`)** | `127.0.0.1:5432` (`aethergate` 库) | 多租户控制面、计费账本、`pgvector` HNSW + `tsvector` GIN 知识切片表、Agent 持久化状态机与幂等工单表 |
| **Redis 7** | `127.0.0.1:6379` | Lua 原子 RPM/TPM 限流 + Redis Streams 优先级作业队列（PEL + `XAUTOCLAIM` + DLQ）+ Pub/Sub SSE 进度实时推送 |

> **零外部付费 API Key 即可完整跑通全部三大子系统！** 默认拓扑自动对接本地 `mockllm (:8084)` 的主备双通道；配置环境变量（见第 8 节）即可零代码改动无缝切换至真实 OpenAI / DeepSeek / 本地 Ollama（网关、RAG Embedding 与 Agent Tool Calling 同步切换）。

---

## 2. 三大子系统核心架构速览（TS / Python 心智桥接）

| 子系统 / 机制 | TS / Python 常见直觉 | `AetherGate` 生产级 Go 实现位置与核心亮点 |
| :--- | :--- | :--- |
| **ORM 隔离 + 原生 SQL 逃生舱** | Prisma / SQLAlchemy 模型直通接口层 | [`internal/domain/`](./internal/domain/) 零第三方依赖；80% 控制面走 GORM + `map[string]any` 防零值丢失；20% `pgvector` RRF 与租约抢占直写原生 SQL（[`gormrepo/rag_repo.go`](./internal/repository/gormrepo/rag_repo.go)） |
| **LLM 流式代理与双维限流** | `EventSource` + QPS 限流 | [`internal/gateway/proxy.go`](./internal/gateway/proxy.go) 零缓冲 Flush + `r.Context()` 断连止损；[`internal/ratelimit/redis_limiter.go`](./internal/ratelimit/redis_limiter.go) Lua 预扣 + `KEEPTTL` 回补；[`internal/billing/ledger.go`](./internal/billing/ledger.go) 整数 `MicroUSD` 微批记账 |
| **企业级 RAG 异步入库 + RRF 混合检索** | 同步传文件 + 纯向量搜报错码漏召回 | [`internal/rag/chunker.go`](./internal/rag/chunker.go) `[]rune` UTF-8 安全 Markdown 切片 + 双语分词；[`gormrepo/rag_repo.go`](./internal/repository/gormrepo/rag_repo.go) 单 SQL CTE `pgvector (<=>)` + `tsvector (GIN)` + RRF 融合 + 租户强隔离 |
| **Redis Streams 作业队列** | 裸 `RPUSH/BLPOP`（崩溃必丢） | [`internal/queue/redis_streams.go`](./internal/queue/redis_streams.go) 3 级加权优先级流 + `SET NX` 防重 + `XREADGROUP` + `PEL` + `XAUTOCLAIM` 孤儿捞回 + 指数退避重试 + DLQ |
| **Agent 持久化状态机与 4 维熔断** | 同步 `while True` 放内存（重启全丢） | [`internal/agent/engine.go`](./internal/agent/engine.go) 乐观锁租约 + 检查点断点续跑 + 4 维熔断（步数/Token 预算/双层超时/死循环）+ `Last-Event-ID` SSE 进度订阅；[`internal/agent/tools.go`](./internal/agent/tools.go) 租户强注入 + 确定性幂等工单 |

---

## 3. 完整代码目录结构

```text
projects/03-aethergate/
├── cmd/
│   ├── mockllm/main.go             # 内置 Mock LLM / Embedding / Tool Calling 服务器 (:8084)
│   ├── server/main.go              # AetherGate 主 API 服务 (:8083)，含严格顺序优雅停机
│   └── worker/main.go              # 独立异步 Worker 进程 (:8086)：RAG 入库 + Agent 状态机 + 过期租约巡检
├── migrations/
│   ├── embed.go                    # //go:embed 内嵌版本化 SQL 迁移（严禁生产 AutoMigrate！）
│   ├── 001_gateway_init.sql        # tenants / api_keys / usage_records 建表与幂等种子
│   └── 002_rag_and_agent.sql       # knowledge_documents / document_chunks(HNSW+GIN) / agent_runs / agent_steps / agent_support_tickets
├── internal/
│   ├── config/                     # 环境变量加载（Mock 默认双通道 / 一键切换真实厂商）
│   ├── domain/                     # 【纯领域层】零第三方依赖！Gateway / RAG / Agent / Queue 领域实体与接口
│   ├── repository/
│   │   ├── gormrepo/               # 【GORM + pgvector 仓储实现】未导出 PO + SQLSTATE 翻译 + 单 SQL RRF + 乐观锁租约
│   │   └── memrepo/                # 并发安全内存仓储（含余弦 + 词法 RRF 与乐观锁，支撑零 Docker 演练与单测）
│   ├── queue/                      # Redis Streams 加权优先级队列 + Pub/Sub 进度总线 + Memory 等价实现
│   ├── ratelimit/                  # Redis Lua 原子 Reserve/Reconcile + 内存等价实现
│   ├── billing/                    # 有界 Channel 非阻塞异步微批账本 + 优雅停机排空
│   ├── gateway/                    # WeightedRouter + SSE 流式代理 + 内部复用 UpstreamClient
│   ├── rag/                        # UTF-8 安全 Markdown 切片器 + 双语分词 + Embedding 客户端 + RAG 服务
│   ├── agent/                      # 持久化异步状态机 + 4 维硬熔断 + 4 大内置安全工具 + SSE 进度订阅
│   ├── mockllm/                    # 双通道 MockLLM（SSE / Embeddings / 故障注入 / ReAct Tool Calling）
│   ├── telemetry/                  # Prometheus 独立 Registry 指标 + OTel Tracer
│   └── transport/http/             # Gin 路由、鉴权中间件、OpenAI / RAG / Agent / Admin 接口
├── docs/
│   ├── architecture.md             # 三子系统全景架构设计、ER 图、时序图、状态机与 AI 审阅哨兵
│   └── adr/
│       ├── 001-gorm-vs-sqlc-retrospective.md
│       ├── 002-redis-task-queue-vs-redpanda.md
│       └── 003-pgvector-hybrid-rag.md
└── api/
    ├── openapi.yaml                # OpenAPI 3.0 完整接口文档（Phase A + Phase B）
    ├── start-aethergate.ps1        # 一键编译并启动 mockllm (:8084) + server (:8083) + worker (:8086)
    ├── stop-aethergate.ps1         # 一键停止全部进程
    ├── test-gateway.ps1            # 阶段 A（LLM 网关 7 大场景）一键验收脚本
    └── test-rag-and-agent.ps1      # 阶段 B（RAG 混合检索 + Agent 状态机与熔断 6 大场景）一键验收脚本
```

---

## 4. 30 秒开箱启动与一键全链路验收（Windows PowerShell 5.1）

### 模式 A：完整生产底座模式（推荐 — PostgreSQL 16 `pgvector` + Redis 7 + 独立 Worker 进程）

```powershell
# 第一步：启动核心底座（PostgreSQL 16 + Redis 7；如需观测面板可改用 --profile all）
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 第二步：一键编译并启动 mockllm (:8084) + server (:8083) + worker (:8086)
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1
```

> 启动后自动执行幂等 SQL 迁移 `001` 与 `002`，内置演示账号：
> - 标准配额 Key：`ag-demo-key-2026`（租户 `tenant-demo`，`RPM=60, TPM=100000`）
> - 紧配额实验 Key：`ag-tight-key-2026`（租户 `tenant-tight`，`RPM=3, TPM=600`，专用于 429 限流与多租户 RAG 隔离实验）
> - 管理员 Key：`ag-admin-2026`（请求头 `X-Admin-Key`）

### 模式 B：零 Docker 极速演练模式（内存仓储 + 进程内嵌 Worker，3 秒跑通全链路）

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1 -StoreMode memory
```

### 一键运行阶段 A + 阶段 B 全量端到端验收脚本

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
# 阶段 A：LLM 网关 7 大场景（SSE、Fallback、断连止损、429 限流、计费、Key 零值禁用、Prometheus）
powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1

# 阶段 B：RAG + Agent 6 大场景（异步上传入库、RRF 精确错误码召回、租户隔离、Agent 多工具 ReAct + SSE 实时流、死循环熔断、队列观测）
powershell -ExecutionPolicy Bypass -File .\api\test-rag-and-agent.ps1
```

实验结束后一键清理后台进程：
```powershell
powershell -ExecutionPolicy Bypass -File .\api\stop-aethergate.ps1
```

---

## 5. 阶段 A 核心手工实验（LLM 网关）

> **Windows PowerShell 5.1 避坑提醒**：统一使用 `curl.exe -N`（不要用裸 `curl` 别名），JSON 请求体通过管道 `$body | curl.exe ... --data-binary "@-"` 传递，杜绝双引号被剥离。

### 实验 1：实时 SSE 逐字流与客户端断连止损
```powershell
$OutputEncoding = New-Object System.Text.UTF8Encoding($false)
'{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Explain SSE backpressure"}]}' | curl.exe -sS -N -i `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  --data-binary "@-"
```

### 实验 2：主通道 429 故障注入 → 首字节前透明降级至备用通道
```powershell
'{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"Test fallback"}]}' | curl.exe -sS -i `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  -H "X-Mock-Primary-Fail: 429" `
  --data-binary "@-"
```

---

## 6. 阶段 B 核心手工实验（RAG 混合检索 + Agent 异步状态机）

### 实验 3：上传 Markdown 知识库文档 → 异步切片向量化 → RRF 混合召回
```powershell
$OutputEncoding = New-Object System.Text.UTF8Encoding($false)

# 1. 上传文档（秒回 202 Accepted，交由 cmd/worker 异步切片并写入 pgvector）
$docBody = '{"title":"pgvector 运维手册","source":"wiki","content":"# 错误码 ERR_PGV_4092\n出现 ERR_PGV_4092 时请使用 vector_cosine_ops 重建 HNSW 索引。"}'
$docResp = ($docBody | curl.exe -sS -X POST "http://127.0.0.1:8083/api/v1/rag/documents" `
  -H "Authorization: Bearer ag-demo-key-2026" -H "Content-Type: application/json" --data-binary "@-") | ConvertFrom-Json
$docId = $docResp.data.id
Write-Host "Uploaded doc_id=$docId status=$($docResp.data.status)"

# 2. 等待 1 秒检查入库状态变为 READY 且 chunk_count > 0
Start-Sleep -Seconds 1
Invoke-RestMethod -Uri "http://127.0.0.1:8083/api/v1/rag/documents/$docId" -Headers @{ Authorization = "Bearer ag-demo-key-2026" } | ConvertTo-Json -Depth 4

# 3. 执行 RRF 混合检索（同时观察 vector_rank、fulltext_rank 与 rrf_score）
'{"query":"ERR_PGV_4092 怎么修复","top_k":3}' | curl.exe -sS -X POST "http://127.0.0.1:8083/api/v1/rag/search" `
  -H "Authorization: Bearer ag-demo-key-2026" -H "Content-Type: application/json" --data-binary "@-"
```

### 实验 4：提交异步 Agent 任务 → 用 `curl.exe -N` 实时追踪每一步 ReAct 工具调用 SSE 流！
```powershell
# 1. 异步提交 Agent Run（同时触发 search_knowledge_base + calculator + create_support_ticket）
$runBody = '{"goal":"查知识库说明 ERR_PGV_4092 原因，计算 (120 + 80) * 15，并创建故障工单","max_steps":8}'
$runResp = ($runBody | curl.exe -sS -X POST "http://127.0.0.1:8083/api/v1/agent/runs" `
  -H "Authorization: Bearer ag-demo-key-2026" -H "Content-Type: application/json" --data-binary "@-") | ConvertFrom-Json
$runId = $runResp.data.id
Write-Host "Submitted run_id=$runId, streaming SSE events..."

# 2. 实时订阅 SSE 进度流（按步收到 event: status -> event: step -> event: done）
curl.exe -sS -N -H "Authorization: Bearer ag-demo-key-2026" "http://127.0.0.1:8083/api/v1/agent/runs/$runId/events"
```

### 实验 5：触发 Agent 四维熔断（重复工具调用死循环即时熔断）
```powershell
$loopResp = ('{"goal":"[MOCK_FORCE_LOOP] 模拟死循环失控","max_steps":8}' | curl.exe -sS -X POST "http://127.0.0.1:8083/api/v1/agent/runs" `
  -H "Authorization: Bearer ag-demo-key-2026" -H "Content-Type: application/json" --data-binary "@-") | ConvertFrom-Json
curl.exe -sS -N -H "Authorization: Bearer ag-demo-key-2026" "http://127.0.0.1:8083/api/v1/agent/runs/$($loopResp.data.id)/events"
```
预期结果：第 2 次重复调用完全相同的 `search_knowledge_base` 参数时，状态机**立刻触发死循环熔断**，写入 `error` 检查点并将运行终结为 `FAILED`（`circuit breaker tripped: repeated identical tool call`），杜绝白烧账单！

---

## 7. 打开 Grafana 专属监控大屏（`AetherGate AI Gateway & RAG/Agent`）

AetherGate 已通过 [`internal/telemetry/metrics.go`](./internal/telemetry/metrics.go) 暴露了 **19 个业务与网关核心指标**，并在基础设施仓库中预置了开箱即看的专属仪表盘 [`aethergate-ai-gateway.json`](../../infra/grafana/provisioning/dashboards/json/aethergate-ai-gateway.json)。

### 7.1 数据采集链路（双进程无缝聚合）

```mermaid
flowchart LR
    Srv["aethergate-server (:8083)<br/>网关 / 限流 / 计费 / 同步 RRF 检索"] -- "GET /metrics (每 5s)" --> Prom["Prometheus (:9090)<br/>job=aethergate-server<br/>project=aethergate"]
    Wrk["aethergate-worker (:8086)<br/>RAG 异步入库 / Agent 状态机 / Redis Streams"] -- "GET /metrics (每 5s)" --> Prom
    Prom -- "Datasource: gx-prometheus" --> Graf["Grafana (:3000)<br/>golangExpert / AetherGate AI Gateway & RAG/Agent"]
```

> **为什么需要同时抓取 `:8083` 与 `:8086`？**  
> 在完整生产模式（`postgres` 模式）下，HTTP 网关与计费运行在 `cmd/server (:8083)`，而异步 RAG 切片入库、Agent 状态机与 Redis Streams 消费运行在独立进程 `cmd/worker (:8086)`。[`infra/prometheus/prometheus.yml`](../../infra/prometheus/prometheus.yml) 已同时配置 `aethergate-server` 与 `aethergate-worker` 两个抓取任务并统一打上 `project="aethergate"` 标签；仪表盘对第 4 组 RAG/Agent 指标按 `project="aethergate"` 聚合，因此**无论运行双进程 `postgres` 模式还是单进程内嵌 Worker 的 `memory` 模式，4 大分组面板均可完整出图**。

### 7.2 Windows PowerShell 3 步打开并验证仪表盘

```powershell
# 1. 启动全量基础设施（含 PostgreSQL + Redis + Prometheus + Grafana + Jaeger）
Set-Location E:\workspace\golangExpert\infra
docker compose --profile all up -d

# 2. 启动 AetherGate 并跑一遍阶段 A + 阶段 B 验收脚本制造真实业务流量
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1
powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1
powershell -ExecutionPolicy Bypass -File .\api\test-rag-and-agent.ps1
```

3. 打开浏览器访问 **[http://localhost:3000](http://localhost:3000)**：
   - 使用默认账号 `admin` / 密码 `admin` 登录（首次弹窗点击右下角 **Skip**）；
   - 点击左侧导航栏 **Dashboards → `golangExpert` 文件夹 → `AetherGate AI Gateway & RAG/Agent`**；
   - 先核对顶部 **AetherGate Targets Health** 面板：`aethergate-server` 与 `aethergate-worker` 均应显示绿色 **`UP`**（若想确认原始抓取状态，也可访问 [http://localhost:9090/targets](http://localhost:9090/targets)）。

### 7.3 四大观测分组看盘要点（面向后端/可观测性初学者）

| 观测分组 | 核心指标与关键 PromQL 原理 | 你应该重点盯什么异常？ |
| :--- | :--- | :--- |
| **1. LLM Gateway 吞吐、延迟与在途流** | `aethergate_http_requests_total`（QPS / 5xx 错误率）、`aethergate_http_request_duration_seconds`（路径 P95）、`aethergate_llm_ttft_seconds`（首字延迟 TTFT P50/P95/P99）、`aethergate_active_sse_streams`（实时在途流） | 压测结束后 **`Active SSE Streams` 必须迅速回落至 `0`**，否则意味着 SSE 连接未正确释放（Goroutine / FD 泄漏）；TTFT P95 飙升优先排查上游模型拥塞 |
| **2. 流控、Fallback 与成本止损** | `aethergate_ratelimit_rejections_total`（RPM/TPM 429）、`aethergate_llm_fallbacks_total`（首字节前故障切换）、`aethergate_llm_client_cancels_total`（断连止损）、`aethergate_llm_tokens_total`（prompt/completion 速率）、`aethergate_llm_cost_micro_usd_total / 1000000`（整数 `MicroUSD` 折算精确美元） | 跑完 `test-gateway.ps1` 后可亲眼看到 `tenant-tight` 的 429 拒绝数、`primary -> backup` Fallback 次数与客户端断连止损计数上升，同时美元成本按 `1 USD = 1,000,000 MicroUSD` 精准换算 |
| **3. 异步计费账本健康度** | `aethergate_billing_queue_depth`（缓冲队列深度）、`aethergate_billing_flushed_records_total`（已微批落库条数）、`aethergate_billing_dropped_records_total`（**P0 丢账告警指标**） | **P0 告警卡片必须常年保持绿色 `0`**！只要变为红色 `>= 1`，代表高并发下异步账本缓冲满或 DB 写失败导致真实营收丢账；`Queue Depth` 正常应迅速排空归零 |
| **4. 企业级 RAG 与 Agent 运行态** | `aethergate_rag_ingest_total` / `aethergate_rag_chunks_created_total`、`aethergate_rag_hybrid_search_duration_seconds`（RRF 混合检索 P50/P95）、`aethergate_worker_tasks_total`（`ok`/`retry`/`dlq`）、`aethergate_agent_runs_total`（终态分布）、`aethergate_agent_steps_total`、`aethergate_agent_tool_duration_seconds` | 跑完 `test-rag-and-agent.ps1` 后可看到 RAG 文档 `ready` 数、切片总数、RRF 耗时、Agent `COMPLETED` 与死循环熔断触发的 `FAILED` 分布，以及 `dlq`（死信队列）是否出现积压 |

### 7.4 生产架构权衡与 AI 代码审计哨兵（Prometheus 基数红线）

> **为什么千万不要照搬教学代码的 `tenant_id` Label 直接上 10 万租户生产集群？**  
> 在 Prometheus 中，每一组唯一的 `(指标名, Label 组合)` 都会在内存维护一条独立时序（**基数 / Cardinality**）。教学项目只有少量演示租户，因此在 `LLMTokensTotal` / `LLMCostMicroUSD` 等指标中保留 `tenant_id` 便于在 Grafana 上直观对比 `tenant-demo` 与 `tenant-tight`。  
> 但若线上有 10 万个租户 × 20 个模型 × 3 个上游 × 2 种方向 = **1,200 万条活跃时序**，会直接把 Prometheus TSDB 内存打爆 OOM！生产演进做法详见 [`internal/telemetry/metrics.go`](./internal/telemetry/metrics.go) 顶部架构注记：
> 1. **Prometheus 监控层降维**：将 `tenant_id` 替换为有限枚举的 `tenant_tier`（`free` / `pro` / `enterprise`）或仅给 Top-N 大客户打标；
> 2. **多租户精确账单下沉数据库**：细粒度按租户对账永远查 PostgreSQL `usage_records`（或 ClickHouse OLAP），不要把时序数据库当财务账本用；
> 3. **AI 审阅必查点**：AI 生成 Gin 监控中间件时常把原始 `c.Request.URL.Path`（含随机 UUID 如 `/api/v1/agent/runs/9f8e...`）直接塞进 `path` Label，上线半小时就能打爆监控内存——本项目在 [`router.go`](./internal/transport/http/router.go) 中严格使用路由模板 `c.FullPath()` 防护。

### 7.5 零基础看盘速懂：3 条典型 PromQL 与排障自测

如果你是第一次在 Grafana 里看 Prometheus 查询语句，记住下面 3 条核心模式即可举一反三：
1. **为什么分位数查询必须带 `_bucket` 与 `sum by (le, ...)`？**  
   `histogram_quantile(0.95, sum by (le, provider, model) (rate(aethergate_llm_ttft_seconds_bucket[1m])))` 中，Histogram（直方图）在 Prometheus 里按预设延迟桶（如 `le="0.1"` 表示 ≤100ms）计数。必须保留桶上界标签 `le`（less than or equal）做聚合，Prometheus 才能按桶分布线性插值算出 P50/P95/P99。
2. **为什么 `test-gateway.ps1` 跑完 2 分钟后，QPS / TTFT 折线归零或变空，而累计 Cost / 429 卡片仍有数字？**  
   折线图用的是 `rate(...[1m])`（过去 1 分钟的每秒变化速率），没有新流量时速率自然归零；而累计 Cost / 429 / 落库总数直接读取单调递增的 **Counter 累计值**，只要进程不重启就会持续保留，方便你慢悠悠切到浏览器复盘实验结果。
3. **常见排障自测（2 分钟检查）**：
   - 打开仪表盘发现 **RAG / Agent 分组无数据**，但 **LLM Gateway 分组有数据**：先看顶部 `AetherGate Targets Health` 卡片，确认 `aethergate-worker (:8086)` 是否显示红色 `DOWN`（若是，检查独立 Worker 进程是否已启动，或 `infra/prometheus/prometheus.yml` 修改后执行 `docker compose --profile observability restart prometheus` 重载配置）。
   - 如果此前已运行过旧版 `grafana` 容器而未看到新仪表盘：Grafana 的 Provisioning 每 30 秒自动扫描 `json/` 目录；等待 30 秒刷新浏览器即可自动出现，无需手动导入 JSON。

---

## 8. 无缝切换至真实 OpenAI / DeepSeek / 本地 Ollama（零代码修改）

只需配置环境变量再启动 `cmd/server` 与 `cmd/worker`，AetherGate 的 **LLM 网关、RAG Embedding 与 Agent ReAct 引擎** 将同步无缝对接真实模型：

```powershell
$env:AETHERGATE_OPENAI_BASE_URL = "https://api.deepseek.com"
$env:AETHERGATE_OPENAI_API_KEY  = "sk-你的真实Key"
$env:AETHERGATE_OPENAI_MODEL    = "deepseek-chat"
# 可选：主厂商故障时自动降级到本地 Ollama
$env:AETHERGATE_BACKUP_BASE_URL = "http://127.0.0.1:11434"
$env:AETHERGATE_BACKUP_MODEL    = "qwen2.5:7b"

# 分别在两个终端启动 API Server 与 Async Worker
go run ./cmd/server
go run ./cmd/worker
```

---

## 9. 运行全量自动化测试与竞态检测

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
go vet ./...
go test -race -v ./...
```

> 说明：[`internal/telemetry/metrics_test.go`](./internal/telemetry/metrics_test.go) 内置了**仪表盘-代码指标契约自动核验测试**，每次执行 `go test` 都会自动解析 `aethergate-ai-gateway.json`，确保所有 PromQL 引用的 `aethergate_*` 指标名与代码 100% 精确一致、零遗漏且 Datasource UID 统一为 `gx-prometheus`。
