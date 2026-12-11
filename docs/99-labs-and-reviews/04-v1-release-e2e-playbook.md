# 04 — `golangExpert` V1.0 全栈真机 Docker 端到端彩排手册（E2E Release Playbook）

> **所属模块**：`docs/99-labs-and-reviews/` — V1.0 正式发版终极真机全栈演练手册  
> **预计完整彩排时长**：45 ~ 75 分钟（本机 Windows + Docker Desktop，32GB 内存环境实测全开内存占用 ~2.3GB–4.5GB，丝滑无压力）  
> **适用对象**：刚学完 Stage 0–4 全部主线教材、准备把 **8 个基础设施容器 + 百万级 PostgreSQL 调优 + 三大核心 Go 工程项目（`GoPulse` / `FlashFlow` V1→V2 / `AetherGate`）** 在同一台 Windows 电脑上从头到尾真机贯通验收的学员  
> **前置总汇与关联入口**：
> - [基础设施底座与端口规划规范](../design/03-infra-and-docker-design.md) · [`infra/` 零基础 Docker 操作指南](../../infra/README.md)
> - [00 — 全阶段架构术语速查表 & 18 条 AI 红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
> - [01 — 7 大高仿真线上故障排查实验室](./01-troubleshooting-labs.md) · [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md)
> - [02 / 02b — 12 道 AI 生成 Go 代码审计题库](./02-ai-generated-go-code-reviews.md) · [03 — 资深架构师系统设计综合自测（L1–L4）](./03-senior-architect-self-assessment.md)

---

## 1. 学习目标与彩排前 1 分钟总览

完成本一页式真机彩排后，你将亲手跑通一条**从底层容器 → 百万行 SQL 内核 → 高并发秒杀架构演进 → AI 原生网关/RAG/Agent 底座 → 三位一体可观测大屏 → 真实大模型切换 → 全仓 21 模块自动化回归**的工业级交付闭环：

- [ ] **阶段 1（底座健康检查）**：一键拉起全部 8 个中间件与可观测性容器，用自动化脚本验证 PostgreSQL (`pgvector` + `pg_stat_statements`)、Redis 7、Redpanda、OTel/Prometheus/Grafana/Jaeger 100% 健康。
- [ ] **阶段 2（百万级大表与 `GoPulse` 实测）**：亲手向 PostgreSQL 灌入 100 万行订单，肉眼见证 `Parallel Seq Scan` → `Index Only Scan (Heap Fetches: 0)` 与 Keyset 游标分页的百倍~千倍提速，并编译就绪自研压测引擎 `GoPulse`。
- [ ] **阶段 3（`FlashFlow` V1 → V2 演进实测）**：同机并排压测 `:8081` (V1 单体) 与 `:8082`/`:9091` (V2 分布式)，验证零超卖、零丢单四层对账，并手持同一笔订单的 `TraceID` 依次在 **Redpanda Console → Jaeger → Grafana** 看到跨 4 进程全链路铁证。
- [ ] **阶段 4（`AetherGate` 全链路与真实模型切换彩排）**：跑通 `mockllm (:8084)` + `server (:8083)` + `worker (:8086)` 的 SSE 流式背压/断连止损/Fallback/429 限流/计费对账、RAG 混合召回与 Agent 状态机熔断，在 Grafana 验收专属大屏，并掌握零代码切换本地 **Ollama** 或真实 OpenAI Compatible API（OpenAI / DeepSeek）。
- [ ] **阶段 5（安全清理与 V1.0 全仓回归收口）**：掌握保留数据停机 vs 彻底清空数据卷的安全边界，并执行 `.\scripts\verify-all.ps1` 完成全仓 **21/21 个 Go 模块 + 0 断链** 的 V1.0 正式验收。

### 1.1 TS / Python 心智对照：为什么架构师交付前必须做“端到端真机彩排”？

| 工程维度 | 3 年前端 / 脚本开发常见习惯 | 后端与全栈资深架构师彩排心智（E2E Playbook） |
| :--- | :--- | :--- |
| **验证范围** | `pnpm test` 绿了、页面能打开就觉得交付完了 | 单元测试只证明“积木各自没错”，**真机端到端彩排**才证明“容器网络、SQL 索引、MQ 偏移量、跨服务 Trace、Prometheus 抓取与真实超时边界”拼在一起能抗压 |
| **环境协同** | 通常只需 1 个终端运行 `pnpm dev` | 需要同时理解 **Docker 容器网络（`gx-net`）**、**宿主机 Go 进程（`127.0.0.1`）** 与 **容器回连宿主机（`host.docker.internal`）** 三种通信视角 |
| **命令兼容性** | 随手复制文档里的 Bash `&&` 与 `curl` | 在 **Windows PowerShell 5.1+** 严格使用分号 `;` 或分行、`$env:KEY="val"`、`curl.exe` 与 `--data-binary "@-"`，杜绝别名与引号剥离坑 |
| **验证证据** | 凭体感“好像挺快、没报错” | 拿量化铁证说话：`EXPLAIN (ANALYZE, BUFFERS)` 的 `Heap Fetches=0`、`GoPulse` 的 RPS/P95/503 对比、四层对账 `is_consistent=true`、Grafana **P0 丢账告警 `= 0`** |

### 1.2 全栈真机彩排全景架构与零冲突端口地图

所有 8 个 Docker 容器与三大项目的全部本机 Go 进程端口均严格对齐 [`docs/design/03-infra-and-docker-design.md`](../design/03-infra-and-docker-design.md)，**全程零端口冲突**：

```mermaid
flowchart TB
    subgraph S1["阶段 1：infra/ Docker 底座（8 容器，Profile=all）"]
        PG[("PostgreSQL 16 + pgvector<br/>:5432 (flashflow / aethergate)")]
        RD[("Redis 7 (AOF + volatile-lru)<br/>:6379")]
        RP[("Redpanda (Kafka 兼容)<br/>:19092 / Console :8085")]
        OBS["可观测性四件套<br/>OTel :4317/:4318 | Prom :9090<br/>Grafana :3000 | Jaeger :16686"]
    end

    subgraph S2["阶段 2：百万级大表 & GoPulse"]
        SQL["lab03_million_rows.sql<br/>100万行 Seq Scan -> Index Only Scan"]
        GP["项目一 GoPulse<br/>自研并发压测引擎 (gopulse.exe)"]
    end

    subgraph S3["阶段 3：项目二 FlashFlow V1 -> V2"]
        FF1["V1 单体 (:8081)<br/>同步行锁 + 连接池瓶颈复现"]
        FF2["V2 分布式 (:8082 + gRPC :9091)<br/>Lua 预扣 + Outbox + Redpanda + Consumer"]
    end

    subgraph S4["阶段 4：项目三 AetherGate AI 底座"]
        AG["server (:8083) + worker (:8086)<br/>LLM Gateway / pgvector RAG / Agent 状态机"]
        LLM["mockllm (:8084)<br/>或零代码切换 Ollama (:11434) / OpenAI / DeepSeek"]
    end

    SQL --> PG
    GP -- "同硬件压测对比" --> FF1
    GP -- "同硬件压测对比" --> FF2
    FF1 --> PG
    FF1 --> RD
    FF2 --> PG
    FF2 --> RD
    FF2 --> RP
    FF2 -. "OTLP :4317 + /metrics" .-> OBS
    AG --> PG
    AG --> RD
    AG --> LLM
    AG -. "/metrics (:8083 & :8086)<br/>+ 可选 OTLP :4317" .-> OBS
```

### 1.3 彩排前 10 秒宿主机自检（Windows PowerShell 5.1+）

> **路径约定**：以下全部命令默认你的仓库位于 `E:\workspace\golangExpert`（如果你克隆在其他目录，只需将开头的 `$RepoRoot` 替换为你本机路径即可）。全手册所有命令 **100% 兼容 Windows PowerShell 5.1+**（无 `&&`，统一使用 `curl.exe` 与 `$env:KEY="val"`）。

```powershell
# 设置仓库根目录变量（方便后续全程复用）
$RepoRoot = "E:\workspace\golangExpert"
Set-Location $RepoRoot

# 1. 确认 Go 1.23+、Docker Desktop 与系统 curl.exe 就绪
go version
docker info --format "Docker Engine v{{.ServerVersion}} | CPUs={{.NCPU}} | Mem={{.MemTotal}}"
curl.exe --version | Select-Object -First 1

# 2. 确认 Windows PowerShell 5.1 向外部原生程序管道传递中文 UTF-8 JSON 不乱码
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$OutputEncoding = $utf8NoBom
[Console]::OutputEncoding = $utf8NoBom
```

> **为什么一定要设置 `$OutputEncoding`？**  
> Windows PowerShell 5.1 默认通过管道（`|`）向 `curl.exe` 或 `docker exec -i` 发送文本时采用旧版 ASCII/GBK 编码，遇到中文知识库内容会变成乱码或非法 UTF-8 字节导致 PostgreSQL/JSON 解析失败。加上上述 3 行后，当前终端窗口全程安全使用无 BOM 的 UTF-8。

---

## 阶段 1：Docker 全量基础设施底座启动与健康检查

### 1.1 启动前端口冲突快速扫描

先确认 9 个宿主机核心端口空闲（无输出即表示全部空闲）：

```powershell
$ports = 5432, 6379, 19092, 8085, 4317, 4318, 9090, 3000, 16686
Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue |
    Where-Object { $ports -contains $_.LocalPort } |
    Select-Object LocalAddress, LocalPort, OwningProcess |
    Sort-Object LocalPort
```

> 若发现前端开发服务器占用了 `3000`（Grafana）或本机安装过 PostgreSQL 占用了 `5432`，请用 `Get-Process -Id <OwningProcess>` 查明并停止冲突进程，或按 [`infra/README.md`](../../infra/README.md) 复制 `.env.example` 为 `.env` 修改宿主机映射端口。

### 1.2 一键拉起全量 `all` Profile（全部 8 个容器）

```powershell
Set-Location "$RepoRoot\infra"
docker compose --profile all up -d
docker compose --profile all ps
```

等待约 10 ~ 20 秒，直到 `gx-postgres`、`gx-redis`、`gx-redpanda`、`gx-prometheus`、`gx-grafana` 状态列均变为 **`(healthy)`**。

### 1.3 运行官方自动验收脚本 `verify-infra.ps1`

```powershell
Set-Location "$RepoRoot\infra"
powershell -ExecutionPolicy Bypass -File .\scripts\verify-infra.ps1 -Profile all
```

**阶段 1 必须看到的硬验收结果（全绿 `0 failed`）**：

```text
[PASS] Docker Daemon                          Engine v2x.x.x
--- [core] PostgreSQL 16 (pgvector) & Redis 7 ---
[PASS] PostgreSQL TCP :5432                   localhost:5432
[PASS] PostgreSQL pg_isready                  /var/run/postgresql:5432 - accepting connections
[PASS] PostgreSQL shared_preload_libraries    value=pg_stat_statements
[PASS] PG DB 'flashflow' extensions           installed=[pg_stat_statements,vector]
[PASS] PG DB 'aethergate' extensions          installed=[pg_stat_statements,vector]
[PASS] Redis TCP :6379                        localhost:6379
[PASS] Redis PING                             reply=PONG
--- [mq] Redpanda (Kafka) & Redpanda Console ---
[PASS] Redpanda Kafka TCP :19092              localhost:19092
[PASS] Redpanda Admin TCP :19644              localhost:19644
[PASS] Redpanda rpk cluster health            Healthy: true
[PASS] Redpanda Console :8085                 http://127.0.0.1:8085/
--- [observability] OTel Collector, Prometheus, Grafana, Jaeger ---
[PASS] OTel Collector gRPC :4317              localhost:4317
[PASS] OTel Collector HTTP :4318              localhost:4318
[PASS] Prometheus :9090                       http://localhost:9090
[PASS] Prometheus -> OTel Collector scrape    health=up (http://otel-collector:8889/metrics)
[PASS] Grafana :3000                          http://localhost:3000 (admin/admin)
[PASS] Jaeger UI :16686                       http://localhost:16686
Summary: 18 passed, 0 failed
```

顺手在浏览器打开并收藏以下 4 个本机观测台（阶段 3 和阶段 4 全程要用）：
- **Redpanda Console**：[http://localhost:8085](http://localhost:8085)（看 MQ Topic / Partition / Offset / Consumer Lag）
- **Prometheus Targets**：[http://localhost:9090/targets](http://localhost:9090/targets)（此时 `prometheus`、`otel-collector`、`redpanda` 为绿 `UP`；宿主机 Go 服务尚未启动，显示 `DOWN` 属正常）
- **Grafana**：[http://localhost:3000](http://localhost:3000)（默认 `admin` / `admin`，首次弹窗点右下角 **Skip**；左侧 **Dashboards → `golangExpert`** 应直接可见 3 张预置大屏）
- **Jaeger**：[http://localhost:16686](http://localhost:16686)（看跨服务全链路 Trace 火焰图）

---

## 阶段 2：百万级大表千倍加速实测 & `GoPulse` 压测引擎就绪

### 2.1 一行命令灌入 100 万行数据并跑完 SQL 演进对比

我们在 [`docs/99-labs-and-reviews/labs/troubleshooting-suite/scripts/lab03_million_rows.sql`](./labs/troubleshooting-suite/scripts/lab03_million_rows.sql) 中预置了完整的可复现百万行 SQL 诊断脚本。在 PowerShell 中直接管道喂入 PostgreSQL 容器执行：

```powershell
Set-Location "$RepoRoot\docs\99-labs-and-reviews\labs\troubleshooting-suite"
Get-Content .\scripts\lab03_million_rows.sql -Raw | docker exec -i gx-postgres psql -U postgres -d flashflow
```

> 脚本耗时约 5 ~ 12 秒，会自动依次执行：**灌入 1,000,000 行订单 + 20,000 行订单明细 → 无索引深分页 `OFFSET 40000` → 查 `pg_stat_statements` Top 慢 SQL → 建 `INCLUDE` 覆盖索引并 `VACUUM ANALYZE` → 对比“有索引+深 `OFFSET`” → 对比“覆盖索引+Keyset 游标分页” → 验证 `ANY($1)` 消除 N+1**。  
> **安全隔离提示**：脚本创建的测试表均带有 `ts_lab03_` 前缀（`ts_lab03_orders` / `ts_lab03_order_items`），与阶段 3 `FlashFlow` 的 `orders` / `products` / `users` 业务表完全隔离，互不冲突。

### 2.2 零数据库基础必看：30 秒读懂屏幕上的 4 组关键铁证

很多前端转后端的同学第一次看到 PostgreSQL 的 `EXPLAIN (ANALYZE, BUFFERS)` 输出会眼花，请对照下表逐段核验你的终端输出：

| 脚本阶段 | 你应该在输出中看到的核心执行计划节点 | 通俗原理解释（为什么快了百倍~千倍？） | 预期指标参考 |
| :--- | :--- | :--- | :--- |
| **优化前（无二级索引 + `SELECT *` + `OFFSET 40000`）** | `Parallel Seq Scan on ts_lab03_orders` + `Sort` | **全表顺序扫描**：PostgreSQL 找不到目录，只能派多个进程把 100 万行（约 25,000+ 个 8KB 数据页）从头翻到尾，再把命中的行丢进内存排序后扔掉前 40,000 条 | `Buffers: shared hit/read` 数万页，耗时 **`30 ~ 200+ ms`** |
| **有覆盖索引，但仍用 `OFFSET 40000`** | `Index Only Scan using idx_ts_lab03_orders_cov` + `Heap Fetches: 0` | 虽然不用翻主表（零回表），但 B-Tree 索引无法“直接跳到第 40,000 条”，仍被迫按顺序白白扫描并丢弃前 `40,020` 条索引项 | `Buffers` 仍有数千页，耗时 **`10 ~ 60 ms`**（越往后翻越慢！） |
| **终极优化（覆盖索引 + Keyset 游标分页）** | `Index Only Scan` + **`Heap Fetches: 0`** | 用 `(created_at, id) < ($ts, $id)` 直接在 B-Tree 上二分定位到锚点，只取紧跟其后的 20 条；且因为 `INCLUDE (amount_cents)` 覆盖了全部查询列 + **`VACUUM ANALYZE`** 刷新了 **Visibility Map（可见性位图，记录哪些数据页对所有事务可见而无需回主表复核）**，实现真正零回表！ | `Buffers` 仅 **`3 ~ 6` 页**，耗时 **`0.03 ~ 0.5 ms`**（稳定千倍提速！） |
| **消灭 N+1 批量拉明细** | `Bitmap Index Scan` / `Index Scan on idx_ts_lab03_items_order_id` | 用单条 `WHERE order_id = ANY($1)` 取代 `for` 循环里的 20 次独立 SQL，把 20 次网络 RTT 压缩为 **1 次** | 耗时 **`< 0.5 ms`** |

> **可选加餐（Go + `pgxpool` 自动化量化版）**：如果你想同时验证 Go 代码层的百万行基准、Redis 缓存防穿透/防击穿（`singleflight`）与 JWT/RBAC 攻防，可顺手跑一遍 Stage 2 Mini-Lab 3：
> ```powershell
> Set-Location "$RepoRoot\docs\02-backend-engineering\labs\lab03-pg-million-rows-and-redis"
> go run ./cmd/lab03 --mode=all --rows=1000000
> ```

### 2.3 编译并热身项目一 `GoPulse`（为阶段 3 同机压测备好武器）

```powershell
Set-Location "$RepoRoot\projects\01-gopulse"
go build -o gopulse.exe ./cmd/gopulse
go test -race -count=1 ./...
.\gopulse.exe --help | Select-Object -First 15
```

> 看到 `ok` 全部通过且 `projects\01-gopulse\gopulse.exe` 生成完毕（根 `.gitignore` 与子目录 `.gitignore` 已忽略 `*.exe`，不会污染 `git status`），即可进入阶段 3！

---

## 阶段 3：`FlashFlow` V1 → V2 高并发架构演进同机实测

本阶段完整重演一名资深架构师的核心成长路径：**“先跑 V1 模块化单体（`:8081`）用 `GoPulse` 把它压爆 → 保留 V1 在线，同机启动 V2 分布式演进版（`:8082` + gRPC `:9091`）→ 同硬件并排对比压测 → 在 Redpanda / Jaeger / Grafana 三大面板亲眼验证分布式一致性与全链路追踪”**。

### 3.1 启动 `FlashFlow V1` 单体（`:8081`）并复现瓶颈

**打开新终端窗口 A（专跑 V1 单体，故意限制 `DB_MAX_CONNS=15` 还原真实高并发连接池天花板）**：

```powershell
Set-Location "E:\workspace\golangExpert\projects\02-flashflow\v1-monolith"
$env:DB_MAX_CONNS = "15"
$env:DB_QUERY_TIMEOUT = "1500ms"
go run ./cmd/server
```

看到日志监听 `:8081` 且完成自动迁移后，回到**主终端窗口 B** 跑一遍 V1 压测诊断脚本（复现 `unsafe` 超卖、`pessimistic` 行锁打爆连接池报 `503 DB_OVERLOADED`、`optimistic` 冲突风暴）：

```powershell
Set-Location "$RepoRoot\projects\02-flashflow\v1-monolith"
powershell -ExecutionPolicy Bypass -File .\scripts\loadtest-v1.ps1
```

> **重点观察 V1 崩溃铁证**：在 `work_ms=30`（模拟事务内 30ms 履约/风控耗时）+ 80 并发打单热点商品时，由于所有请求都在 PostgreSQL 里排队抢同一行 `SELECT ... FOR UPDATE` 悲观行锁，15 条数据库连接瞬间全部占满，后续请求超时触发 **`HTTP 503 DB_OVERLOADED`**，吞吐量跌至几十 RPS！这就是我们必须演进到 V2 的量化铁证（详见 [`v1-loadtest-postmortem.md`](../../projects/02-flashflow/docs/v1-loadtest-postmortem.md)）。

### 3.2 启动 `FlashFlow V2` 分布式四服务（`:8082` + gRPC `:9091`）并运行同机对比压测

**保持终端窗口 A 的 V1 (`:8081`) 继续运行**（因为 V1 和 V2 端口完全错开），在**主终端窗口 B** 一键启动 V2 全部 4 个微服务进程（`inventory-rpc :9091`、`order-api :8082`、`outbox-relay`、`order-consumer`）：

```powershell
Set-Location "$RepoRoot\projects\02-flashflow\v2-distributed"
powershell -ExecutionPolicy Bypass -File .\scripts\start-v2.ps1
```

接着执行 **V1 vs V2 同机 `GoPulse` 并排压测与四层最终一致性对账脚本**（脚本检测到 `:8081` 在线会自动执行同机并排对比）：

```powershell
Set-Location "$RepoRoot\projects\02-flashflow\v2-distributed"
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark-v1-vs-v2.ps1
```

**阶段 3 必须看到的量化演进铁证**（参考 [`v1-vs-v2-benchmark.md`](../../projects/02-flashflow/docs/v1-vs-v2-benchmark.md)）：

| 对比维度（相同 15 连接池、库存 100、`work_ms=30`、`-c 80 -n 300`） | `FlashFlow V1` (`:8081`) | `FlashFlow V2` (`:8082` + `:9091`) | 演进收益本质 |
| :--- | :--- | :--- | :--- |
| **秒杀核心受理吞吐（RPS）** | `~60 ~ 120 RPS` | **`1,500 ~ 4,000+ RPS`** | Redis Lua 原子预扣 + 无行锁写 `orders` & `outbox_events`，把 30ms 重履约剥离到异步链路 |
| **连接池被打爆 `HTTP 503`** | 大量 `503 DB_OVERLOADED` | **`0` 次 `503`** | 热点行锁争抢彻底从同步入口消失 |
| **库存与订单四层对账** | 同步强一致（但高并发雪崩） | **`超卖=0`、`PG剩余=0`、`Redis剩余=0`、`已确认=100`、`Outbox待发=0`、`一致性=True`** | **Transactional Outbox（事务发件箱）** + Redpanda 手动提交 + `consumed_events` 幂等 + gRPC `inventory_deductions` 双重幂等 |

### 3.3 手持单一 `TraceID` 穿越三大可观测性控制台

下面发送 1 笔干净的 V2 秒杀请求，亲手拿 `TraceID` 走一遍“**PowerShell → Redpanda Console → Jaeger → Grafana**”的闭环验收：

```powershell
# 1. 登录普通买家（V2 :8082）
$login = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8082/api/v1/auth/login" `
  -ContentType "application/json" -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
$token = $login.data.tokens.access_token

# 2. 发起一笔带幂等键的异步秒杀请求（返回 202 Accepted 与唯一 trace_id）
$res = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8082/api/v1/orders/seckill" `
  -Headers @{ Authorization = "Bearer $token"; "X-Idempotency-Key" = "e2e-trace-$(Get-Random)" } `
  -ContentType "application/json" -Body '{"product_id":1,"quantity":1,"work_ms":20}'

Write-Host "OrderNo=$($res.data.order.order_no) InitialStatus=$($res.data.order.status) TraceID=$($res.data.trace_id)"

# 3. 等待 1 秒后查询订单终态：应已由异步消费者通过 gRPC 核销并推进为 confirmed
Start-Sleep -Seconds 1
$ord = Invoke-RestMethod -Method Get -Uri "http://127.0.0.1:8082/api/v1/orders/$($res.data.order.id)" `
  -Headers @{ Authorization = "Bearer $token" }
Write-Host "FinalStatus=$($ord.data.status)"
```

现在打开刚才收藏的三个浏览器页面，逐项打卡核验（若你跳过 `3.2` 直接跑本步且商品 1 恰好无库存报 `409`，先跑一遍 `3.2` 或调用 `/api/v1/admin/products/1/reset-stock` 补满库存即可）：
1. **Redpanda Console**（[http://localhost:8085](http://localhost:8085)）：
   - 点左侧 **Topics → `flashflow.order.created` → Messages**：点开最新一条消息，亲眼看到订单 JSON Payload 以及 Headers 里的 W3C **`traceparent`** 字段（分布式追踪标准上下文头，携带 `trace_id` 与父 `span_id`，这就是跨异步 MQ 链路依然不断链的秘密！）。
   - 点左侧 **Consumer Groups → `flashflow-order-fulfillment`**：确认 **`Summed Lag = 0`**（消费滞后量，即“已生产但尚未消费”的积压消息总数，`0` 代表全部追平）。
2. **Jaeger UI**（[http://localhost:16686](http://localhost:16686)）：
   - 在左上角 **Lookup by Trace ID** 框粘贴上面打印的 `TraceID` 回车，你将看到一条跨越 **4 个独立 Go 进程**的完整瀑布火焰图：
     `flashflow-order-api`（HTTP + Redis Lua + PG 写单与 Outbox）→ `flashflow-outbox-relay`（扫描发件箱投递 Redpanda）→ `flashflow-order-consumer`（拉取消息 + 幂等）→ `flashflow-inventory-rpc`（gRPC 核销库存）。
3. **Grafana**（[http://localhost:3000](http://localhost:3000)，`admin/admin`）：
   - 进入 **Dashboards → `golangExpert` → `FlashFlow V1 vs V2 Distributed Pipeline`**：同屏对比 `:8081` (V1) 与 `:8082` (V2) 的 QPS 峰值、P95 延迟、`pgxpool` 连接池争用与 Outbox 积压归零曲线！

### 3.4 阶段 3 收尾（释放 `FlashFlow` 进程，为阶段 4 留出清爽日志）

```powershell
# 停止 V2 全部 4 个后台进程
Set-Location "$RepoRoot\projects\02-flashflow\v2-distributed"
powershell -ExecutionPolicy Bypass -File .\scripts\stop-v2.ps1
```

同时切回**终端窗口 A**，按 `Ctrl+C` 优雅停止 `FlashFlow V1`（观察日志输出优雅停机完成提示）。

---

## 阶段 4：`AetherGate` 全链路验收、Grafana 专属看板与真实模型切换彩排

本阶段完整验收 Stage 4 旗舰 AI 底座 **`AetherGate`** 的三大子系统：**LLM 统一流式网关 + 企业级 `pgvector` 混合 RAG + Agent 持久化异步状态机**，并在 Grafana 验收专属预置仪表盘，最后演练零代码切换本地 Ollama 或真实商用大模型。

### 4.1 一键启动完整三进程架构（`mockllm :8084` + `server :8083` + `worker :8086`）

```powershell
Set-Location "$RepoRoot\projects\03-aethergate"
# 可选：开启 OTel 链路追踪上报，同步在 Jaeger (:16686) 查看 AetherGate Trace
$env:AETHERGATE_ENABLE_OTEL = "true"
powershell -ExecutionPolicy Bypass -File .\api\start-aethergate.ps1
```

确认输出以下三行全绿：
- `[OK] mockllm (:8084) is healthy`
- `[OK] aethergate-server (:8083) is healthy`
- `[OK] aethergate-worker (:8086) is healthy`

### 4.2 跑通阶段 A（LLM 网关 7 大场景）与阶段 B（RAG + Agent 6 大场景）自动化验收

```powershell
Set-Location "$RepoRoot\projects\03-aethergate"

# 1. 阶段 A：SSE 流式对话 / 主通道 429 自动 Fallback / 400 禁降级 / 客户端断连止损 / RPM+TPM 429 限流 / Embeddings + MicroUSD 计费账本 / Prometheus
powershell -ExecutionPolicy Bypass -File .\api\test-gateway.ps1

# 2. 阶段 B：文档 202 异步切片入库 -> READY / RRF 混合检索精准命中 ERR_PGV_4092 + 多租户隔离 / Agent 多步 ReAct 工具 + SSE 实时流 / 死循环四维熔断 / Redis Streams 队列观测
powershell -ExecutionPolicy Bypass -File .\api\test-rag-and-agent.ps1
```

**预期验收标准**：两套脚本均 100% 输出绿色 `[PASS]` / `ALL 7 END-TO-END CHECKS PASSED!`。

### 4.3 亲眼看一眼“零缓冲 SSE 逐字打字”与“Agent 实时步骤推送”

自动化脚本跑得很快，强烈建议再亲手敲一遍这两条 `curl.exe -N`（`-N` 关闭 curl 客户端输出缓冲）交互命令，用肉眼感受流式背压和实时状态机进度（注意：命令 B 依赖 `4.2` 已异步入库的 `ERR_PGV_4092` 知识文档；若你跳过了 `4.2`，请先运行 `test-rag-and-agent.ps1`）：

```powershell
# A. 实时观看 LLM 网关 SSE 逐字输出（注意响应头 Content-Type: text/event-stream 与 X-Accel-Buffering: no）
'{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"用三句话说明 Go 后端流式代理为什么要关闭全局 http.Client.Timeout"}]}' | curl.exe -sS -N -i `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  --data-binary "@-"

# B. 异步提交一个多工具 Agent 任务（秒回 202），再用 curl.exe -N 实时观看 event: status -> event: step -> event: done
$runResp = ('{"goal":"查知识库说明 ERR_PGV_4092 原因，计算 (120 + 80) * 15，并创建故障工单","max_steps":8}' | curl.exe -sS `
  -X POST "http://127.0.0.1:8083/api/v1/agent/runs" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  --data-binary "@-") | ConvertFrom-Json
curl.exe -sS -N -H "Authorization: Bearer ag-demo-key-2026" "http://127.0.0.1:8083/api/v1/agent/runs/$($runResp.data.id)/events"
```

### 4.4 打开 Grafana 验收 `AetherGate AI Gateway & RAG/Agent` 专属仪表盘

等待 5 ~ 10 秒让 Prometheus 完成新一轮拉取（每 5 秒抓取一次 `:8083/metrics` 与 `:8086/metrics`），打开浏览器访问 **[http://localhost:3000](http://localhost:3000)** → **Dashboards → `golangExpert` → `AetherGate AI Gateway & RAG/Agent`**，对照下表逐组验收：

| 仪表盘分组 | 必查面板与预期健康形态 | 发现异常怎么查？ |
| :--- | :--- | :--- |
| **顶部：AetherGate Targets Health** | `aethergate-server (:8083)` 与 `aethergate-worker (:8086)` 均显示绿色 **`UP`** | 若为红色 `DOWN`，访问 [http://localhost:9090/targets](http://localhost:9090/targets) 看具体报错，或执行 `docker compose --profile observability restart prometheus` 重载抓取配置 |
| **第 1 组：LLM Gateway 吞吐、延迟与在途流** | HTTP QPS 有峰值、5xx 错误率为 `0%`、**TTFT（Time To First Token，首字延迟）** P50/P95/P99 有曲线；测试结束后 **`Active SSE Streams` 必须精确归零 `0`** | 若 `Active SSE Streams` 停在 `> 0`，说明存在 SSE 连接未释放或协程泄漏 |
| **第 2 组：流控、Fallback 与成本止损** | 可见 `tenant-tight` 的 **429 限流拒绝数 > 0**、**`mock-primary -> mock-backup` Fallback > 0**、**Client Cancel Stop-Loss > 0**、以及按 `MicroUSD / 1,000,000` 折算的美元累计成本 | 若全为 0，确认已跑过 `test-gateway.ps1` 且时间窗口设为 `Last 15 minutes` |
| **第 3 组：异步计费账本健康度** | `Billing Flushed Records` 持续增长、`Billing Queue Depth` 排空归零、**`P0 Billing Dropped Records` 卡片保持绿色 `0`** | **生产最高优先级告警**：只要变为红色 `>= 1` 即代表异步记账队列满或 DB 写失败导致真实营收丢账！ |
| **第 4 组：企业级 RAG 与 Agent 运行态** | RAG 文档 `ready` 计数 > 0、切片总数 > 0、**RRF（Reciprocal Rank Fusion，向量+全文倒数排名融合）** 混合检索耗时曲线有数据；Agent 终态同时包含 `COMPLETED` 与熔断触发的 `FAILED`、`dlq`（死信）为 `0` | 若本组无数据而前 3 组有数据，多半是独立进程 `worker (:8086)` 未启动或 Prometheus 尚未抓取 `:8086` |

> 若开启了 `$env:AETHERGATE_ENABLE_OTEL = "true"`，此时打开 **Jaeger**（[http://localhost:16686](http://localhost:16686)）并在 Service 下拉框选择 **`aethergate-server`**，也能看到 `gateway.chat_completions`、`gateway.embeddings` 等网关 Span！

### 4.5 一键切换至本地 **Ollama** 或真实 OpenAI Compatible API（零代码修改）

彩排完内置 `mockllm` 后，你可以按需用下方 **PowerShell 环境变量模板**把 AetherGate 零代码切换到真实模型引擎。

> **两个极易踩中的实操大坑（切换前必看 10 秒！）**：
> 1. **`AETHERGATE_OPENAI_BASE_URL` 末尾绝对不要带 `/v1`！**  
>    AetherGate 在 [`internal/gateway/proxy.go`](../../projects/03-aethergate/internal/gateway/proxy.go) 与 [`internal/gateway/client.go`](../../projects/03-aethergate/internal/gateway/client.go) 中会自动在 `BaseURL` 后拼接 `/v1/chat/completions` 与 `/v1/embeddings`。如果你写成 `http://127.0.0.1:11434/v1`，实际会请求 `/v1/v1/chat/completions` 导致 **`404 Not Found`**！
> 2. **区分“单模型覆盖（`AETHERGATE_OPENAI_MODEL`）”与“Chat + Embedding 同时跑 RAG”**：  
>    - 若你设置了 `$env:AETHERGATE_OPENAI_MODEL = "qwen2.5:7b"`，该变量会强制改写发往上游的 `model` 字段，非常方便跑 **LLM 对话网关**；
>    - 若你要同时跑 **企业级 RAG（需要调用 `/v1/embeddings`）**，则应**不设置 `AETHERGATE_OPENAI_MODEL`**（或留空），改为：Chat 请求体直接传 `"model": "qwen2.5:7b"`（或 `"gpt-4o-mini"`），并通过 `$env:AETHERGATE_EMBEDDING_MODEL` 指定向量模型（如 Ollama 的 `"nomic-embed-text"` 或 OpenAI 的 `"text-embedding-3-small"`）；AetherGate 内置的 `NormalizeVector(..., 384)` 会自动对齐 `pgvector` 的 `vector(384)` 维度！

先停止默认 Mock 模式进程，再按你的目标厂商选用下面三套模板之一：

```powershell
# 先停掉默认 mock 模式
Set-Location "$RepoRoot\projects\03-aethergate"
powershell -ExecutionPolicy Bypass -File .\api\stop-aethergate.ps1
```

#### 模板 A：切换至本机免费 **Ollama**（支持流式对话 + RAG Embedding 全离线真实模型！）

```powershell
# 前置：已安装 Ollama 并拉取过模型：
#   ollama pull qwen2.5:7b
#   ollama pull nomic-embed-text

Set-Location "$RepoRoot\projects\03-aethergate"
$env:AETHERGATE_STORE_MODE       = "postgres"
$env:AETHERGATE_OPENAI_NAME      = "local-ollama"
$env:AETHERGATE_OPENAI_BASE_URL  = "http://127.0.0.1:11434"   # 注意：不带 /v1！
$env:AETHERGATE_OPENAI_API_KEY   = "ollama"
$env:AETHERGATE_OPENAI_MODEL     = ""                         # 留空，以便 Chat 用 qwen2.5:7b，RAG 用 nomic-embed-text
$env:AETHERGATE_EMBEDDING_MODEL  = "nomic-embed-text"
$env:AETHERGATE_TTFT_MS          = "30000"                    # 本地冷启动模型首字加载放宽至 30s

# 终端 1 启动 API Server (:8083)
go run ./cmd/server
# 终端 2（复制上述同样 $env: 后）启动独立 Worker (:8086)
# go run ./cmd/worker
```

验证调用本地 Ollama（实时流式吐字）：

```powershell
'{"model":"qwen2.5:7b","stream":true,"messages":[{"role":"user","content":"用一句话总结 Go 的 Channel 哲学"}]}' | curl.exe -sS -N `
  -X POST "http://127.0.0.1:8083/v1/chat/completions" `
  -H "Authorization: Bearer ag-demo-key-2026" `
  -H "Content-Type: application/json" `
  --data-binary "@-"
```

#### 模板 B：切换至真实 **OpenAI**（主）+ 本地 **Ollama**（备用自动降级！）

```powershell
Set-Location "$RepoRoot\projects\03-aethergate"
$env:AETHERGATE_STORE_MODE       = "postgres"
$env:AETHERGATE_OPENAI_NAME      = "openai-primary"
$env:AETHERGATE_OPENAI_BASE_URL  = "https://api.openai.com"   # 注意：不带 /v1！
$env:AETHERGATE_OPENAI_API_KEY   = "sk-替换为你的真实OpenAIKey"
$env:AETHERGATE_OPENAI_MODEL     = ""                         # 留空以同时兼容 gpt-4o-mini 与 text-embedding-3-small
$env:AETHERGATE_EMBEDDING_MODEL  = "text-embedding-3-small"
$env:AETHERGATE_TTFT_MS          = "15000"

# 可选：主通道遇 429/5xx/超时时，自动无缝降级到本地 Ollama！
$env:AETHERGATE_BACKUP_NAME      = "ollama-fallback"
$env:AETHERGATE_BACKUP_BASE_URL  = "http://127.0.0.1:11434"
$env:AETHERGATE_BACKUP_API_KEY   = "ollama"
$env:AETHERGATE_BACKUP_MODEL     = "qwen2.5:7b"

go run ./cmd/server
# 若同时体验异步 RAG 入库与 Agent 工作流，请另开终端复制上述 $env: 后运行：
# go run ./cmd/worker
```

#### 模板 C：切换至 **DeepSeek** 或任意 OpenAI Compatible 聚合网关（侧重 Chat 网关体验）

```powershell
Set-Location "$RepoRoot\projects\03-aethergate"
$env:AETHERGATE_STORE_MODE       = "postgres"
$env:AETHERGATE_OPENAI_NAME      = "deepseek-primary"
$env:AETHERGATE_OPENAI_BASE_URL  = "https://api.deepseek.com" # 注意：不带 /v1！
$env:AETHERGATE_OPENAI_API_KEY   = "sk-替换为你的真实DeepSeekKey"
$env:AETHERGATE_OPENAI_MODEL     = "deepseek-chat"            # 强制将任意请求模型映射为 deepseek-chat
$env:AETHERGATE_TTFT_MS          = "20000"

go run ./cmd/server
# 若同时体验 Agent 异步工作流（不调用 /v1/embeddings），另开终端复制上述 $env: 后运行：
# go run ./cmd/worker
```

> **提示**：切回默认零成本学习模式时，关闭当前 PowerShell 窗口（或用 `Remove-Item Env:AETHERGATE_*` 清空当前会话环境变量），即可继续用 `.\api\start-aethergate.ps1` 一键运行内置 `mockllm` 拓扑。

---

## 阶段 5：安全清理、数据卷归档与 V1.0 全仓自动化回归收口

### 5.1 停止全部本机 Go 应用进程

```powershell
# 1. 停止 AetherGate (mockllm + server + worker)
Set-Location "$RepoRoot\projects\03-aethergate"
powershell -ExecutionPolicy Bypass -File .\api\stop-aethergate.ps1

# 2. 确认 FlashFlow V2 已停止
Set-Location "$RepoRoot\projects\02-flashflow\v2-distributed"
powershell -ExecutionPolicy Bypass -File .\scripts\stop-v2.ps1

# 3. 清理当前会话可能设置的临时环境变量
Remove-Item Env:AETHERGATE_* -ErrorAction SilentlyContinue
Remove-Item Env:DB_MAX_CONNS, Env:DB_QUERY_TIMEOUT -ErrorAction SilentlyContinue
```

### 5.2 按需选择 Docker 底座停机与数据清理策略（严防误删数据！）

> **必记铁律**：因为 `infra/docker-compose.yml` 使用了 `--profile`，执行停止或清理命令时**必须显式带上 `--profile all`**，否则绑定了 Profile 的容器会被遗漏在后台继续占用内存！

| 你的目标 | Windows PowerShell 命令（在 `infra/` 目录执行） | 容器状态 | PostgreSQL / Redis / Redpanda / Grafana 数据 |
| :--- | :--- | :--- | :--- |
| **日常下班暂停，下次秒恢复（推荐）** | `docker compose --profile all stop` | 停止但保留 | **100% 保留**（百万行表、RAG 切片、账单全都在） |
| **移除容器与网络，但保留全部数据** | `docker compose --profile all down` | 移除 | **100% 保留**（Named Volumes 未删除） |
| **彻底清空数据卷，恢复全新出厂态** | `docker compose --profile all down -v` | 移除 | **⚠️ 永久清空！**下次 `up -d` 会重新执行 `01-init-databases.sql` |

```powershell
# 推荐：日常彩排完毕，安全停机释放内存（保留数据卷便于随时复盘）
Set-Location "$RepoRoot\infra"
docker compose --profile all stop

# 如需彻底重置出厂干净环境（会清空所有数据库与队列数据，请确认后再运行）：
# docker compose --profile all down -v
```

### 5.3 执行 V1.0 终审一键全仓回归门禁（21 个 Go 模块 + 全仓 0 断链）

无论 Docker 容器是否处于停止状态（全仓单元测试均做到了零外部容器依赖），随时可以在仓库根目录运行全仓验收脚本 [scripts/verify-all.ps1](../../scripts/verify-all.ps1)：

```powershell
Set-Location $RepoRoot
.\scripts\verify-all.ps1
```

**V1.0 正式发版终审通过标准**：
- **Go Modules**：`21/21` 全部 `PASS`（全量 `go vet ./...` + `go test -race -count=1 ./...` 零警告、零数据竞态）；
- **Markdown Links**：全仓所有教程、设计文档、项目 README、ADR 相对链接扫描 **`0` 条断链**；
- **Git 工作区**：执行 `git status` 干净，无未忽略的 `.exe` / `.prof` / `.env` 临时产物残留。

---

## 6. 全栈彩排高发踩坑红黑榜与 AI 运维脚本审校哨兵

### 6.1 高发踩坑速查（遇到报错 10 秒定位）

| 常见故障现象 | 90% 的真实根因 | 一句话精准修复 |
| :--- | :--- | :--- |
| PowerShell 运行 `curl -s ...` 报 `找不到参数“s”` | PowerShell 5.1 把 `curl` 别名映射给了 `Invoke-WebRequest` | 一律显式写 **`curl.exe`** 或改用 `Invoke-RestMethod` |
| `curl.exe -d '{"a":1}'` 发给 Go 服务报 JSON 解析失败 | PowerShell 5.1 传参数给外部 `.exe` 时会剥离内层双引号 | 改用管道 **`'{"a":1}' \| curl.exe ... --data-binary "@-"`**，并提前设置 `$OutputEncoding` 为 UTF-8 |
| Prometheus Targets 里 `flashflow-*` 或 `aethergate-*` 一直 `DOWN` | 宿主机 Go 进程未启动，或 Windows 防火墙拦截了来自 WSL2 虚拟网卡的 `8081/8082/8083/8086` 端口 | 先在宿主机确认 `curl.exe http://127.0.0.1:8083/metrics` 有输出；若有输出但容器抓不到，在 `infra/` 重启 Prometheus 或放行 WSL2 局域网入站规则 |
| 跑 `lab03_million_rows.sql` 后看到 `Index Only Scan` 但 `Heap Fetches > 0` | 刚建完索引未执行 `VACUUM ANALYZE`，PostgreSQL 的 Visibility Map 尚未标记数据页“全可见” | 对目标表执行 `VACUUM ANALYZE ts_lab03_orders;` 后重跑 `EXPLAIN (ANALYZE, BUFFERS)` 即可归零 |
| 切换 Ollama/OpenAI 后网关报 `404 Not Found` | `AETHERGATE_OPENAI_BASE_URL` 末尾多写了 `/v1`，被拼接成了 `/v1/v1/chat/completions` | 去掉末尾 `/v1`，改为 `http://127.0.0.1:11434` 或 `https://api.openai.com` |
| 执行 `docker compose down` 后容器还在跑 | 忘了加 `--profile all`，Docker Compose 只关了无 Profile 服务 | 补敲 `docker compose --profile all down`（或 `stop`） |

### 6.2 AI 生成全栈运维/验收脚本的 4 大审校哨兵

> 如果今后你让 AI 帮你写跨服务 E2E 彩排脚本或 CI 回归流水线，Review 时重点盯紧这 4 条红线：
> 1. **在 Windows 脚本里混入 Bash 语法**：AI 习惯性在 PowerShell 脚本里写 `FOO=bar go run .`、`cmd1 && cmd2` 或裸 `curl -X POST`，在 PowerShell 5.1 直接语法报错——必须要求纯 PowerShell 5.1 语法并显式设置 `$ErrorActionPreference = "Stop"`。
> 2. **用 `Start-Sleep 10` 盲等服务启动**：AI 写联调脚本常靠硬 `sleep` 赌容器或进程启动完成，机器稍慢就偶发失败——正确做法是像 `start-aethergate.ps1` / `verify-infra.ps1` 那样**轮询 `/healthz` / `/readyz` + 有界超时**。
> 3. **把真实 API Key 或 `.env` 写死在验收脚本里**：永远通过 `$env:KEY` 运行时注入，并核查 `.gitignore` 是否覆盖 `.env`、`*.exe`、`*.prof`。
> 4. **只测“HTTP 返回 200/202”却不做异步终态对账**：异步架构（FlashFlow V2 的 Outbox+MQ、AetherGate 的异步计费与 RAG Worker）里 `202` 只代表“受理成功”，合格的 E2E 脚本必须像 `benchmark-v1-vs-v2.ps1` 与 `test-rag-and-agent.ps1` 一样**闭环核对数据库终态、队列消费完结与零丢账指标**！

---

## 7. 彩排复盘思考题（全课程融会贯通自检）

跑完整套真机彩排后，试着不翻笔记，用 3 分钟回答下面 3 个串联全仓的架构问题：

1. **跨阶段机制对比**：在阶段 3（`FlashFlow V2`）里我们用 **Redpanda (Kafka 协议)** 做异步秒杀削峰，而在阶段 4（`AetherGate`）里我们却用 **Redis Streams** 做 RAG 文档切片与 Agent 异步作业队列。既然底座里已经跑着 Redpanda 了，为什么不把 AetherGate 也全接进 Redpanda？（提示：从任务优先级、单任务耗时与分区重平衡 Rebalance、重跑控制角度思考）
2. **异步系统的“真实验收边界”**：在阶段 3 压测 `FlashFlow V2` 时，`GoPulse` 显示 300 个请求在 0.1 秒内就全部返回了；为什么 `benchmark-v1-vs-v2.ps1` 还要额外调用 `Wait-V2Consistent` 轮询 `/api/v1/admin/products/1/stats`？如果此时 `order-consumer` 进程意外崩溃没启动，会发生丢单或超卖吗？
3. **可观测性反推排障**：在阶段 4 跑完 `AetherGate` 压测后，你在 Grafana 上发现：`Active SSE Streams` 正常归零、`Billing Flushed Records` 正常增长，但 **`P0 Billing Dropped Records` 突然变成了 `12`**。在不重启服务的前提下，你应该先查代码里哪一条缓冲链路？最可能是什么原因导致的？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立作答再核对）</summary>

1. **Redis Streams vs Redpanda 选型边界（详见 [`projects/03-aethergate/docs/adr/002-redis-task-queue-vs-redpanda.md`](../../projects/03-aethergate/docs/adr/002-redis-task-queue-vs-redpanda.md)）**：
   - `FlashFlow V2` 的订单事件流追求**超高吞吐、严格按 `product_id` 分区局部有序、多下游独立广播订阅（库存/风控/报表各自消费同一份日志）且需要按偏移量重放**，这是 Kafka/Redpanda 的绝对主场；
   - `AetherGate` 的 RAG 切片和 Agent 执行属于**长耗时、变长任务（几秒到几十秒）、需要多级优先级队列（如付费租户高优 vs 批量入库低优）与按单任务粒度失败退避重试/取消**；如果放进 Kafka，单个慢 Agent 会严重阻塞同 Partition 后续消息甚至触发 `max.poll.interval.ms` 误判 Rebalance 风暴！用 Redis Streams（配 `XREADGROUP` + `PEL` + `XAUTOCLAIM` 孤儿捞回 + 优先级加权轮询）才是更轻、更稳的架构选择。
2. **异步受理 vs 最终一致性对账（详见 [`projects/02-flashflow/docs/v2-architecture.md`](../../projects/02-flashflow/docs/v2-architecture.md)）**：
   - `GoPulse` 测到的是同步入口 `order-api` 返回 **`202 Accepted`** 的吞吐（此时已完成 Redis Lua 预扣 + 同事务写 `orders` 与 `outbox_events`）；真正的订单核销还需经由 `outbox-relay → Redpanda → order-consumer → inventory-rpc (gRPC)` 异步收敛，因此必须轮询四层对账直到 `is_consistent == true`。
   - 即使 `order-consumer` 当场崩溃，也**绝对不会超卖（Redis Lua 与 PG 唯一约束守底）也不会丢单（消息安全持久化在 Redpanda 日志中，Consumer 遵循手动 Commit Offset，重启恢复后会自动从上次提交位点继续消费并靠 `consumed_events` + `inventory_deductions` 双重幂等核销完毕）**！
3. **P0 计费丢账根因排查（详见 [`projects/03-aethergate/internal/billing/ledger.go`](../../projects/03-aethergate/internal/billing/ledger.go)）**：
   - AetherGate 为了不让写数据库拖慢用户的 SSE 对话响应，采用了**有界 Channel 非阻塞异步微批落库**（默认缓冲 `AETHERGATE_BILLING_BUFFER=1024`，批量 `32` 条或 `500ms` 刷盘一次）。
   - 当 `aethergate_billing_dropped_records_total > 0` 时，说明两条路之一出了问题：① **瞬时突发流量打满了 1024 有界 Channel**（伴随 `aethergate_billing_queue_depth` 持续贴近上限），新账单走非阻塞 `default` 分支丢弃；② **PostgreSQL 写入变慢或短暂抖动**导致后台 flush 协程消费不及或批量入库报错。
   - 排查顺序：先看 `Billing Queue Depth` 曲线 + `server.err.log` 里的 DB 错误日志 + PG `pg_stat_statements`；生产级强化方案包括调大缓冲与批量写入参数、落盘本地 WAL 降级文件或把计费事件接入持久化队列（Redpanda）实现金融级零丢账。

</details>

---

## 🎉 恭喜你完成 `golangExpert` V1.0 全栈架构师真机彩排！

走到这里，你已经亲手在自己电脑上从零跑通了 **Go 并发引擎 → 百万行 SQL 内核调优 → 单体到高并发分布式演进 → 全链路可观测性 → AI 网关 / 混合 RAG / Agent 异步状态机 → 全仓 21 模块自动化回归** 的全部工业级工程闭环。

推荐把这套伴学武器库留在手边，随时查阅与复盘：
- 根入口全景导航：[`README.md`](../../README.md)
- 随身术语与 18 条 AI 红线约束：[00 — 全阶段架构术语速查表 & AI 红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
- 7 大线上故障排查实验室：[01 — 故障排查实验室](./01-troubleshooting-labs.md) · [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md)
- 12 道 AI 代码审计题库：[02 — 上篇](./02-ai-generated-go-code-reviews.md) · [02b — 下篇](./02b-ai-code-reviews-security-distributed-ai.md)
- L1–L4 毕业能力评估大考：[03 — 资深架构师系统设计综合自测题库](./03-senior-architect-self-assessment.md)
