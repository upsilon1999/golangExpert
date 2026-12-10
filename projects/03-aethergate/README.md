# 项目三：`AetherGate` — 生产级 AI 统一网关、RAG 知识库与 Agent 后端底座

> **所属阶段**：Stage 4 旗舰实战项目（当前已交付 **阶段 A：`M3-T3` Mock LLM + LLM 统一网关核心**；阶段 B `M3-T4` 将增量叠加 RAG 混合检索与 Agent 异步状态机）  
> **前置阅读**：
> - [01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度选型 ADR](../../docs/04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md)
> - [03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费](../../docs/04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md)
> - [02 — 三大核心项目架构详细设计](../../docs/design/02-projects-architecture.md)
> - [03 — 本机 Docker 基础设施与端口规划设计](../../docs/design/03-infra-and-docker-design.md)

---

## 1. 系统边界与端口规划（严格对齐全局设计）

| 进程 / 组件 | 监听地址 | 核心职责 |
| :--- | :--- | :--- |
| **`aethergate-server`** (`cmd/server`) | `http://127.0.0.1:8083` | 统一 LLM Gateway（Gin + GORM + Redis Lua + Prometheus `/metrics` + OTel） |
| **`aethergate-mockllm`** (`cmd/mockllm`) | `http://127.0.0.1:8084` | 内置双通道 Mock LLM & Embedding Server（支持 `/primary` + `/backup` 故障注入与断连统计） |
| **PostgreSQL 16 (`pgvector`)** | `127.0.0.1:5432` (`aethergate` 库) | 多租户控制面（`tenants`、`api_keys`）与异步计费账本（`usage_records`） |
| **Redis 7** | `127.0.0.1:6379` | Lua 原子 RPM + TPM 两阶段分布式限流 |

> **零外部付费 API Key 即可完整运行！** 默认拓扑自动对接本地 `mockllm (:8084)` 的主备双通道；配置 2 个环境变量即可 0 代码改动无缝切换到真实 OpenAI / DeepSeek / 本地 Ollama（见第 6 节）。

---

## 2. TS / Python 工程师快速心智桥接 + 阶段 A 架构全景图

| 核心机制 | 前端 TS / Python 常见直觉 | `AetherGate` 生产级 Go 实现位置与关键设计 |
| :--- | :--- | :--- |
| **ORM 边界隔离** | Prisma / SQLAlchemy 模型直通接口层 | [`internal/domain/`](./internal/domain/) 零 GORM 依赖；[`internal/repository/gormrepo/models.go`](./internal/repository/gormrepo/models.go) 未导出 PO + `map[string]any` 防零值丢失 |
| **SSE 流式代理** | `EventSource` / `StreamingResponse` | [`internal/gateway/proxy.go`](./internal/gateway/proxy.go) 禁用 `c.SSEvent()`，用 `http.NewResponseController` 零缓冲 Flush + `bufio.Reader` 防 64KB 截断 |
| **限流防超刷** | 只按 QPS / RPM 限流 | [`internal/ratelimit/redis_limiter.go`](./internal/ratelimit/redis_limiter.go) 双 Redis Lua 脚本实现 **RPM + TPM 预扣（Reserve）+ 流后 `KEEPTTL` 回补（Reconcile）** |
| **异步财务账本** | 请求末尾同步 `INSERT` + `float` 算钱 | [`internal/billing/ledger.go`](./internal/billing/ledger.go) 有界 Channel 微批落库 + `UNIQUE(request_id)` 幂等 + **`int64 MicroUSD`** 纯整数计价 |
| **优雅停机防丢账** | `Ctrl+C` 直接杀进程 | [`cmd/server/main.go`](./cmd/server/main.go) 严格顺序：`httpSrv.Shutdown()` → `ledger.Close()` 排空 → 关闭 Redis/PG |

```mermaid
flowchart LR
    Client["业务客户端 / OpenAI SDK<br/>PowerShell / curl.exe"] --> Gin["AetherGate API (:8083)<br/>Gin + RequestID + OTel + /metrics"]
    Gin --> Auth["1. API Key SHA-256 鉴权<br/>GORM TenantRepo (零 PO 泄漏)"]
    Auth --> RL["2. Redis Lua 双维限流<br/>RPM + TPM 原子预扣 Reserve"]
    RL -- "超限" --> R429["HTTP 429<br/>+ Retry-After"]
    RL -- "放行" --> Router["3. 多上游权重路由器<br/>Priority 分层 + 故障冷却 Cooldown"]

    Router -->|"Priority 1 (主通道)"| P1["mock-primary (:8084/primary)<br/>或真实 OpenAI / DeepSeek"]
    Router -. "429 / 5xx / TTFT 超时<br/>首字节前自动 Fallback" .-> P2["mock-backup (:8084/backup)<br/>或备用 Ollama / 厂商"]

    P1 --> SSE["4. SSE 零缓冲流式代理<br/>ResponseController.Flush + TCP 背压<br/>+ bufio.Reader (>64KB 无截断)<br/>+ r.Context() 断连止损"]
    P2 --> SSE
    SSE -->|"实时 Chunk 透传"| Client

    SSE -. "流结束/断连后<br/>context.WithoutCancel(2s)" .-> Recon["5. Redis Lua 回补 Reconcile<br/>多退少补 TPM"]
    SSE -. "非阻塞入队有界 Channel" .-> Ledger["6. AsyncBillingLedger<br/>微批写入 + ON CONFLICT 幂等<br/>+ int64 MicroUSD 精确计费"]
    Ledger --> PG[("PostgreSQL 16<br/>aethergate 库")]
```

---

## 3. 代码目录与架构分层说明（Clean Architecture + GORM 隔离）

```text
projects/03-aethergate/
├── cmd/
│   ├── mockllm/main.go             # 内置 Mock LLM & Embedding 服务器 (:8084)
│   └── server/main.go              # AetherGate 主网关 (:8083)，含严格顺序优雅停机
├── migrations/
│   ├── embed.go                    # //go:embed 内嵌版本化 SQL 迁移（严禁生产 AutoMigrate！）
│   └── 001_gateway_init.sql        # tenants / api_keys / usage_records 建表与幂等种子
├── internal/
│   ├── config/config.go            # 环境变量加载（Mock 默认双通道 / 一键切换真实厂商）
│   ├── domain/                     # 【纯领域层】零第三方依赖！实体、哨兵错误、MicroUSD 整数计费、Token 估算
│   ├── repository/
│   │   ├── gormrepo/               # 【GORM 仓储实现】未导出 PO + 显式映射 + SQLSTATE 翻译 + 防零值更新
│   │   └── memrepo/                # 并发安全内存仓储（支撑离线单测与零 Docker 极速演练）
│   ├── ratelimit/                  # Redis Lua 原子 Reserve/Reconcile + 内存等价实现
│   ├── billing/                    # 有界 Channel 非阻塞异步微批账本 + 优雅停机全量排空
│   ├── gateway/                    # WeightedRouter 权重/冷却路由 + Engine SSE/Embeddings 流式代理
│   ├── mockllm/                    # 可复用双通道 MockLLM Handler（含故障注入与断连止损统计）
│   ├── telemetry/                  # Prometheus 独立 Registry 指标 + OTel Tracer（无 Collector 优雅降级）
│   └── transport/http/             # Gin 路由装配、SHA-256 鉴权、OpenAI 兼容接口与 Admin 控制面
└── api/
    ├── openapi.yaml                # OpenAPI 3.0 完整接口文档
    ├── start-aethergate.ps1        # 一键编译并后台启动 :8084 + :8083
    ├── stop-aethergate.ps1         # 一键停止服务
    └── test-gateway.ps1            # 7 大核心场景一键验收脚本（Windows PowerShell + curl.exe）
```

> **回顾 Stage 4A 铁律**：打开 [`internal/domain/`](./internal/domain/) 检查任意文件的 `import`，你会看到它**零引入 `gorm`、`gin`、`redis` 或 `pgx`**；所有 GORM 标签（`tenantModel`、`apiKeyModel`、`usageRecordModel`）全部未导出并锁死在 [`internal/repository/gormrepo/models.go`](./internal/repository/gormrepo/models.go) 内！

---

## 4. 30 秒开箱启动指南（Windows PowerShell 5.1）

### 模式 A：完整生产底座模式（推荐 — 连接本机 Docker PostgreSQL + Redis）

```powershell
# 第一步：启动核心底座（PostgreSQL 16 + Redis 7；如想看 Prometheus/Grafana/Jaeger 可用 --profile all）
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 第二步：一键编译并启动 mockllm (:8084) 与 aethergate-server (:8083)
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1
```

> 服务启动后会自动执行幂等 SQL 迁移 [`migrations/001_gateway_init.sql`](./migrations/001_gateway_init.sql) 并写入两个演示 API Key（仅存 SHA-256 哈希）：
> - 标准配额 Key：`ag-demo-key-2026`（租户 `tenant-demo`，`RPM=60, TPM=100000`）
> - 紧配额实验 Key：`ag-tight-key-2026`（租户 `tenant-tight`，`RPM=3, TPM=600`，专用于 5 秒触发 429 限流！）
> - 管理员 Key：`ag-admin-2026`（通过请求头 `X-Admin-Key` 传入）

### 模式 B：零 Docker 极速演练模式（无需启动容器，3 秒跑通全链路）

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1 -StoreMode memory
```

> **手动分终端启动调试方式**（方便实时观察 JSON 结构化日志）：
> ```powershell
> # 终端 1：启动内置 Mock LLM (:8084)
> go run ./cmd/mockllm
>
> # 终端 2：启动 AetherGate 主网关 (:8083)
> go run ./cmd/server
> ```

### 一键运行 7 大核心场景验收脚本

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1
```

实验结束后一键清理后台进程：
```powershell
powershell -ExecutionPolicy Bypass -File .\api\stop-aethergate.ps1
```

---

## 5. 核心能力手工逐项实验（PowerShell + `curl.exe`）

> **Windows PowerShell 5.1 两大必知避坑提醒**：
> 1. PowerShell 中裸敲 `curl` 是 `Invoke-WebRequest` 别名，不支持 `-N` 实时流式输出，务必使用 **`curl.exe -N`**；
> 2. PowerShell 5.1 直接向 `curl.exe -d '{"a":"b"}'` 传参时会偷偷剥离内部双引号导致 JSON 解析失败！统一采用 **`$body | curl.exe ... --data-binary "@-"`** 管道传参最稳妥。

### 实验 1：观察实时 SSE 逐字输出与网关观测响应头
```powershell
$OutputEncoding = New-Object System.Text.UTF8Encoding($false)
'{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Explain SSE backpressure"}]}' | curl.exe -sS -N -i `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  --data-binary "@-"
```
你会看到响应头包含 `X-Accel-Buffering: no`、`X-AetherGate-Provider: mock-primary`、`X-AetherGate-Fallback: false`、`X-RateLimit-Remaining-Requests`、`X-RateLimit-Remaining-Tokens`，以及网关自动注入 `stream_options.include_usage=true` 后上游返回的精确 `usage` 尾帧与 `data: [DONE]`。

### 实验 2：主通道 429/500 故障注入 → 首字节前透明降级至备用通道
```powershell
'{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"Test fallback"}]}' | curl.exe -sS -i `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  -H "X-Mock-Primary-Fail: 429" `
  --data-binary "@-"
```
预期结果：HTTP 状态码仍为 **`200 OK`**，但响应头变为 **`X-AetherGate-Provider: mock-backup`** 且 **`X-AetherGate-Fallback: true`**！此时查询管理接口可看到 `mock-primary` 已自动进入 15 秒冷却期：
```powershell
Invoke-RestMethod -Uri "http://127.0.0.1:8083/api/v1/admin/providers" -Headers @{ "X-Admin-Key" = "ag-admin-2026" } | ConvertTo-Json -Depth 4
```

### 实验 3：验证客户端中途断连止损（防白烧上游信用卡 + 防白嫖计费）
```powershell
# 1. 重置 mock 计数
Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8084/mock/reset" | Out-Null

# 2. 发起 30 帧慢速流，但 0.4 秒后客户端强行断开 TCP（模拟前端点“停止生成”）
'{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"Long report"}]}' | curl.exe -sS -N --max-time 0.4 `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  -H "X-Mock-Chunk-Count: 30" `
  -H "X-Mock-Chunk-Delay-Ms: 80" `
  --data-binary "@-"

# 3. 核查上游是否真的停止生成（chunks_sent 远小于 30 且 canceled_midstream = 1！）
(Invoke-RestMethod -Uri "http://127.0.0.1:8084/mock/stats").primary

# 4. 等待 600ms 后核查账单明细：记录带有 client_canceled=true, estimated=true, cost_micro_usd>0
Start-Sleep -Milliseconds 600
(Invoke-RestMethod -Uri "http://127.0.0.1:8083/v1/usage/records?limit=3" -Headers @{ Authorization = "Bearer ag-demo-key-2026" }).data | ConvertTo-Json -Depth 4
```

### 实验 4：验证 GORM 零值更新安全（创建 Key → 禁用 `is_active: false` → 立刻返回 403）
```powershell
# 创建新 Key（明文仅展示一次）
$created = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8083/api/v1/admin/api-keys" `
  -Headers @{ "X-Admin-Key" = "ag-admin-2026" } -ContentType "application/json" `
  -Body '{"tenant_id":"tenant-demo","name":"temp-rotation-key"}'
Write-Host "New Key ID=$($created.data.id) RawKey=$($created.api_key)"

# 禁用该 Key（底层使用 map[string]any 更新，绝不会被 GORM 结构体零值跳过！）
Invoke-RestMethod -Method Patch -Uri "http://127.0.0.1:8083/api/v1/admin/api-keys/$($created.data.id)/status" `
  -Headers @{ "X-Admin-Key" = "ag-admin-2026" } -ContentType "application/json" `
  -Body '{"is_active":false}' | ConvertTo-Json -Depth 3

# 立即拿刚禁用的 Key 调用 -> 返回 HTTP 403 Forbidden
curl.exe -sS -o NUL -w "HTTP %{http_code}`n" -H "Authorization: Bearer $($created.api_key)" "http://127.0.0.1:8083/v1/models"
```

---

## 6. 无缝切换至真实 OpenAI / DeepSeek / 本地 Ollama（零代码修改）

只要配置环境变量再启动 `cmd/server`，AetherGate 立刻从内置 Mock 切换为真实大模型上游（且依然完整保留多租户鉴权、Redis 限流、断连止损与计费账本）：

### 方案 A：接入 DeepSeek / OpenAI 官方接口（可选挂本地 Ollama 作为备用降级通道）
```powershell
$env:AETHERGATE_OPENAI_BASE_URL = "https://api.deepseek.com"
$env:AETHERGATE_OPENAI_API_KEY  = "sk-你的真实Key"
$env:AETHERGATE_OPENAI_MODEL    = "deepseek-chat"
# 可选：主厂商故障时自动降级到本地 Ollama！
$env:AETHERGATE_BACKUP_BASE_URL = "http://127.0.0.1:11434"
$env:AETHERGATE_BACKUP_MODEL    = "qwen2.5:7b"

go run ./cmd/server
```

### 方案 B：接入纯本地 Ollama（零网费、隐私不出本机）
```powershell
$env:AETHERGATE_OPENAI_BASE_URL = "http://127.0.0.1:11434"
$env:AETHERGATE_OPENAI_API_KEY  = "ollama"
$env:AETHERGATE_OPENAI_MODEL    = "qwen2.5:7b"

go run ./cmd/server
```

---

## 7. 运行全量自动化测试与竞态检测

```powershell
Set-Location E:\workspace\golangExpert\projects\03-aethergate
go vet ./...
go test -race -v ./...
```

---

## 8. 架构自测与 AI 代码审阅哨兵

1. **为什么 `cmd/server/main.go` 中 `http.Server.WriteTimeout` 必须为 `0`，而 `gateway.Engine` 里 `http.Client.Timeout` 也必须为 `0`？**
2. **在 `internal/gateway/proxy.go` 中，如果把 `reconcileAsyncSafe` 里的 `context.WithoutCancel(parentCtx)` 误改成直接传 `parentCtx`，线上会出现什么隐蔽灾难？**
3. **为什么优雅停机必须严格遵守 `httpSrv.Shutdown()` → `ledger.Close()` → `sqlDB.Close()` 的先后顺序，颠倒前两步会发生什么？**

<details>
<summary>点击展开架构师参考分析思路</summary>

1. **双 `Timeout = 0` 的本质**：`http.Server.WriteTimeout` 和 `http.Client.Timeout` 都是针对**整个请求从开始到响应体读/写完毕**的绝对总时长。LLM 深度推理 SSE 流可能持续 60~180 秒，设 15~30 秒死超时会在流吐到一半时硬掐断 TCP！正确做法是用 **Dial 超时 + TTFT 首字响应头超时 + 每帧静默 `ChunkIdleTimeout` + `rc.SetWriteDeadline(now + idle)` 动态续期**，既保护正常长流，又能秒踢僵尸连接。
2. **误传 `parentCtx` 导致 TPM 死锁**：当客户端主动断连时，`parentCtx`（即 `r.Context()`）已经变成 `context.Canceled`。如果拿它去调 `redis.Eval` 执行 `Reconcile` 回补预扣的 TPM，Redis 客户端会直接报 `context canceled` 失败——导致该租户被预扣的几千 Token 配额一整分钟都无法退还！必须用 `context.WithoutCancel(parentCtx)` 剥离取消信号（同时保留 TraceID），再包一层 2 秒独立超时。
3. **优雅停机顺序铁律**：如果先调用 `ledger.Close()` 关闭计费 Channel，再调 `httpSrv.Shutdown()`，那么正在收尾的在途 SSE 流调用 `ledger.Enqueue()` 时，即使有 `RWMutex` 防 panic，这些在途请求的账单也会全部变成 `dropped` 丢账！先等 `httpSrv.Shutdown()` 让所有在途流收尾并完成最后一次 `Enqueue()`，再 `ledger.Close()` 把缓冲通道排空写进 PostgreSQL，最后关闭 DB 连接池，才能实现真正的**零丢账优雅停机**。

</details>
