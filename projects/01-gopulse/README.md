# GoPulse — 高并发 HTTP 压测与站点健康巡检引擎

> **对应阶段**：Stage 1 结业实战项目（纯 Go 1.23+ 标准库，零外部依赖、零数据库依赖）  
> **学习定位**：把 Stage 1 所学的 **Worker Pool、Channel 流水线、手写限速器、`sync.Pool`、`context.Context` 优雅停机、`http.Transport` 调优、`-race` 与 `pprof`** 熔铸成一个真正能上阵的工程工具。在 Stage 2–3 中，你还将直接用本工具压垮 `FlashFlow` V1 单体，并量化验证 V2 分布式演进收益！

---

## 1. 快速上手（零外网，Windows PowerShell 2 分钟跑通）

为了让你无需依赖任何外部网站或 Docker，项目内置了一个零依赖的本地 HTTP 靶机 `cmd/mocktarget`（默认监听 `127.0.0.1:18080`）。

### 第一步：启动本地靶机（终端窗口 A）

```powershell
cd projects/01-gopulse
go run ./cmd/mocktarget
```

你会看到靶机自动暴露了 4 个演练接口：
- `GET /work`：模拟真实后端接口（默认延迟 5ms + 抖动 3ms，16KB 响应体，支持 `--fail-rate` / `--payload-bytes` 调整）
- `GET /flaky`：自动周期性故障端点（前 2 次 200 → 连续 4 次 503 → 后 4 次 200），专为演练巡检告警与自动恢复设计
- `GET /health` + `POST /admin/fail?on=true`：支持手动注入和恢复故障
- `POST /echo`：回显请求体字节数，验证 `POST` + Header + Body 发包

### 第二步：编译或直接运行 GoPulse（终端窗口 B）

```powershell
cd projects/01-gopulse
go build -o gopulse.exe ./cmd/gopulse
```
> **提示**：你也可以不生成 `.exe`，直接把下文命令中的 `.\gopulse.exe` 替换为 `go run ./cmd/gopulse`。本项目目录已内置 `.gitignore`，编译生成的 `gopulse.exe` 与 `*.prof` 不会被误提交到 Git。

#### 场景 A：按总请求数压测（`-c` 并发数 + `-n` 总请求数）
```powershell
.\gopulse.exe -c 20 -n 500 http://127.0.0.1:18080/work
```

#### 场景 B：按持续时长 + QPS 限速 + JSON 报告输出（`-d` + `--rate` + `--json`）
```powershell
.\gopulse.exe -c 30 -d 5s --rate 100 --timeout 2s --json http://127.0.0.1:18080/work
```

#### 场景 C：发送 POST 请求与自定义 Header（为后续压测 `FlashFlow` 秒杀下单热身）
```powershell
# 注意：Windows PowerShell 5.1 向原生 .exe 传含双引号的 JSON 时需用 \" 转义，防止内层引号被 PowerShell 剥离
.\gopulse.exe -m POST -c 10 -n 100 -H "Content-Type: application/json" -H "X-Request-Source: gopulse" -b '{\"sku\":\"FLASH-001\",\"qty\":1}' http://127.0.0.1:18080/echo
```

#### 场景 D：体验 `Ctrl+C` 优雅停止并打印阶段报告
```powershell
# 启动一个 60 秒的长压测，运行 3 秒后按下 Ctrl+C
.\gopulse.exe -c 20 -d 60s http://127.0.0.1:18080/work
```
> **观察要点**：按下 `Ctrl+C` 后，GoPulse 会在毫秒级停止派发新请求、安全收尾在途协程、排空结果通道，并输出带有 `[!] 注意：检测到中断信号...以下为已完成部分的阶段报告` 提示的完整统计报表，**绝不崩溃、绝不丢统计、绝不泄漏协程**！

#### 场景 E：站点健康巡检模式（连续失败阈值告警 + 自动恢复通知）
```powershell
# 针对 /flaky 每 500ms 探测一次，连续失败 3 次触发 [ALERT]，服务恢复后触发 [RECOVERED]
.\gopulse.exe monitor --interval 500ms --threshold 3 --count 10 http://127.0.0.1:18080/flaky
```
预期终端输出（直观看到 `HEALTHY → DEGRADED → ALERTING → HEALTHY` 状态机闭环）：
```text
[14:20:01] #001 OK   state=HEALTHY  status=200 latency=1.12ms
[14:20:01] #002 OK   state=HEALTHY  status=200 latency=0.85ms
[14:20:02] #003 FAIL state=DEGRADED status=503 latency=0.91ms    (连续失败=1, 原因=unexpected status 503 (expected 200))
[14:20:02] #004 FAIL state=DEGRADED status=503 latency=0.77ms    (连续失败=2, 原因=unexpected status 503 (expected 200))
[14:20:03] #005 FAIL state=ALERTING status=503 latency=0.84ms    <<< [ALERT] 连续失败 3 次，触发告警！
[14:20:03] #006 FAIL state=ALERTING status=503 latency=0.79ms    (连续失败=4, 原因=unexpected status 503 (expected 200))
[14:20:04] #007 OK   state=HEALTHY  status=200 latency=0.93ms    <<< [RECOVERED] 服务已恢复健康！
```

你也可以手动对 `/health` 注入故障（Windows PowerShell）：
```powershell
# 窗口 B 持续巡检 /health
.\gopulse.exe monitor --interval 1s --threshold 3 http://127.0.0.1:18080/health

# 窗口 C 注入故障 / 恢复健康（注意 PowerShell 使用 curl.exe 或 Invoke-RestMethod）
Invoke-RestMethod -Method Post "http://127.0.0.1:18080/admin/fail?on=true"
Invoke-RestMethod -Method Post "http://127.0.0.1:18080/admin/fail?on=false"
```

---

## 2. 命令行参数速查表

### 压测模式：`gopulse [load] [flags] <url>`

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-c`, `--concurrency` | `10` | 并发 Worker Goroutine 数量 |
| `-n`, `--requests` | `100`（未设 `-d` 时） | 总请求数 |
| `-d`, `--duration` | `0` | 持续压测时长（如 `10s`、`1m`），与 `-n` 同时指定时先到者停止 |
| `--rate` | `0` | 全局 QPS 限速（次/秒，`0` 表示不限速） |
| `--burst` | `1` | 令牌桶瞬时突发容量（默认 `1` 实现平滑匀速发包） |
| `--timeout` | `5s` | 单次请求端到端超时 |
| `-m`, `--method` | `GET` | HTTP 请求方法（`GET`/`POST`/`PUT`/`DELETE` 等） |
| `-H`, `--header` | 无 | 自定义请求头，格式 `"Key: Value"`，可重复多次传入 |
| `-b`, `--body` | 空 | HTTP 请求体内容 |
| `--json` | `false` | 以格式化 JSON 输出报告（便于自动化脚本解析） |
| `--pprof` | `false` | 开启本地安全 `pprof` 调试服务（仅绑定 `127.0.0.1:6060`） |
| `--pprof-addr` | `127.0.0.1:6060` | 自定义 `pprof` 监听地址 |
| `--disable-keepalive` | `false` | `[实验开关]` 禁用 HTTP Keep-Alive（对比长短连接吞吐） |
| `--max-idle-per-host` | `0`（自动调优） | `[实验开关]` 手动覆盖 `MaxIdleConnsPerHost`（设为 `2` 复现标准库默认陷阱） |
| `--no-drain-body` | `false` | `[实验开关]` 跳过 `resp.Body` 排空（大响应体下复现连接复用失效） |
| `--no-pool` | `false` | `[实验开关]` 禁用 `sync.Pool` 复用统计结构体 |

### 巡检模式：`gopulse monitor [flags] <url>`

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `--interval` | `2s` | 探活周期 |
| `--threshold` | `3` | 连续失败达到该次数时触发 `[ALERT]` 告警 |
| `--expect-status` | `200` | 期望 HTTP 状态码（设为 `0` 表示接受任意 `2xx`） |
| `--timeout` | `3s` | 单次探活超时时间 |
| `--count` | `0` | 最大探测次数（`0` 表示持续运行直至按下 `Ctrl+C`） |
| `--json` | `false` | 实时输出每行一条 JSON 事件（NDJSON，Newline-Delimited JSON）+ 最终 JSON 摘要 |
| `--pprof` | `false` | 开启本地安全 `pprof` 调试端点（`127.0.0.1:6060`） |

---

## 3. 必做四组性能调优与工程对比实验

> 不要只信文字结论！请亲手在 Windows PowerShell 中依次运行以下 4 组实验，亲眼观察数据差距，再结合 [ADR-001](./docs/adr/001-transport-and-pool-tuning.md) 深入理解底层原因。

### 实验 1：一键运行全量自测套件与竞态/零泄漏门禁

```powershell
cd projects/01-gopulse
go vet ./...
go test -v -race ./...
```
**验收标准**：全部包 100% `PASS`，重点观察：
- `TestClient_ConnectionReuseAndDrainBody`：验证调优长连接 20 次请求只建 **1 条 TCP 连接**，禁用长连接或不排空 300KB 响应体则建 **20 条 TCP 连接**；
- `TestRunner_GracefulShutdownZeroGoroutineLeak`：验证中途取消 Context 后 `Interrupted=true` 且协程数回到基线（零泄漏）。

### 实验 2：`http.Transport` 连接池调优与 `resp.Body` 排空 Benchmark 对比

```powershell
cd projects/01-gopulse
# 注意：Windows 默认仅有 16,384 个动态临时端口，使用 -benchtime=300x 可稳定获得对比数据且不打满系统 TIME_WAIT 端口表
go test -run=^$ -bench=BenchmarkClient -benchmem -benchtime=300x ./internal/client
```
你会看到类似如下量化对比（同时打印自定义指标 `tcp_conns`）：
- `KeepAliveTuned` vs `DefaultMaxIdle2` vs `NoKeepAlive`：未调优或禁用长连接时，新建 TCP 连接数暴涨 **2.7x ~ 7.5x**，单请求耗时飙升 **~1.3x ~ 2.5x**！
- `DrainBody_300KB` vs `NoDrainBody_300KB`：超过 Go 标准库 256KB 后台兜底阈值的大响应体若不排空，**300 次请求被迫新建 300 条 TCP 连接**，耗时翻倍以上！

### 实验 3：`sync.Pool` 复用 `*metrics.Result` 堆分配对比

```powershell
cd projects/01-gopulse
go test -run=^$ -bench=BenchmarkResultPool -benchmem -benchtime=500ms ./internal/metrics
```
**预期结果**：
- `BenchmarkResultPool_Enabled`：`~0.6 ns/op`，**`0 B/op`，`0 allocs/op`**
- `BenchmarkResultPool_Disabled`：`~18.5 ns/op`，**`64 B/op`，`1 allocs/op`**

### 实验 4：实战开启 `--pprof` 在高压压测中采集 CPU 与堆火焰图

1. 在终端 A 启动零延迟高压靶机（模拟高吞吐打压）：
   ```powershell
   go run ./cmd/mocktarget -latency 0s -jitter 0s -payload-bytes 4096
   ```
2. 在终端 B 启动带 `--pprof` 的 20 秒压测：
   ```powershell
   .\gopulse.exe -c 32 -d 20s --pprof http://127.0.0.1:18080/work
   ```
3. 在终端 C 立刻抓一次 5 秒 CPU Profile 并查看热点函数：
   ```powershell
   go tool pprof -top "http://127.0.0.1:6060/debug/pprof/profile?seconds=5"
   ```
   也可以用浏览器直观查看当前实时 Goroutine 数量：打开 `http://127.0.0.1:6060/debug/pprof/goroutine?debug=1`（你会清晰看到恰好 `32` 个 Worker + `1` 个 Aggregator，清晰干净、毫无泄漏！）。

---

## 4. 项目文档与深度阅读导览

1. **架构与核心源码导读**：[`docs/architecture.md`](./docs/architecture.md) — 详解三段式并发流水线、令牌桶算法、连接池底层原理、有界蓄水池采样、巡检状态机、高发踩坑与 AI 审校哨兵。
2. **核心架构决策记录**：[`docs/adr/001-transport-and-pool-tuning.md`](./docs/adr/001-transport-and-pool-tuning.md) — 深入剖析连接池配置、`resp.Body` 排空（含新版 Go 256KB 兜底机制源码真相）与 `sync.Pool` 适用边界的完整 Trade-off。
3. **Stage 0–1 术语与 AI 红线总表**：[`docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`](../../docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md) — 随时核对 Go 并发与内存底线。

---

## 5. Stage 1 结业自检清单（全打勾即可进入 Stage 2！）

- [ ] 我已在本机跑通 `go vet ./...` 和 `go test -race ./...`，全部通过零竞态。
- [ ] 我已亲手对比过 `BenchmarkClient`（Keep-Alive / `MaxIdleConnsPerHost=2` / `DrainBody`）和 `BenchmarkResultPool` 的真实数据。
- [ ] 我已亲手在 `mocktarget` 上跑通压测模式（含 `Ctrl+C` 阶段报告）、巡检告警与恢复闭环，以及 `--pprof` 采样。
- [ ] 我能不看代码口述出 GoPulse 三段式流水线为什么按 `close(jobs) → workersWG.Wait() → close(results) → <-aggDone` 的顺序停机。

> **下一站预告（Milestone 2）**：恭喜完成 Stage 0–1 与第一个完整 Go 工程项目 `GoPulse`！接下来我们将进入 **Stage 2 & 3**：搭建本机 Docker 完整中间件栈（PostgreSQL 16 + Redis 7 + Redpanda + Prometheus/Grafana/Jaeger），深入 `net/http` → Gin、PostgreSQL 锁与百万级索引调优，并亲手用你刚刚构建的 `GoPulse` 去把项目二 `FlashFlow` V1 单体打爆！
