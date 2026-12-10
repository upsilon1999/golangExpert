# Mini-Lab 3 — 高可用稳定性工程 & OpenTelemetry 可观测性与慢接口排障实验

> **配套教材**：
> - [04a — 高可用稳定性工程：限流、熔断、`singleflight`、退避重试与并发扇出](../../04a-resilience-patterns.md)
> - [04b — 可观测性三位一体（OTel / Prometheus / Grafana / Jaeger）与接口变慢 10 分钟排障 SOP](../../04b-observability-and-troubleshooting-sop.md)

---

## 1. 目录结构

```text
lab03-resilience-and-observability/
├── internal/
│   ├── resilience/            # 对应 04a：五大高可用核心模式（含并发与 -race 单元测试）
│   │   ├── ratelimit.go       # 单机令牌桶 + Redis Lua 分布式令牌桶脚本
│   │   ├── breaker.go         # 三态熔断器（CLOSED / OPEN / HALF-OPEN）
│   │   ├── singleflight.go    # SafeSingleflight（WithoutCancel + 独立超时 + 防连坐）
│   │   ├── retry.go           # 指数退避 + Full Jitter + 错误白名单 + Context 感知
│   │   ├── fanout.go          # errgroup 强依赖并发扇出 + 弱依赖优雅降级
│   │   └── resilience_test.go
│   └── observability/         # 对应 04b：三位一体可观测与慢故障注入服务
│       ├── telemetry.go       # OpenTelemetry TracerProvider（OTLP gRPC / Stdout 双模式）
│       ├── slog_trace.go      # 自动注入 trace_id / span_id 的 slog.Handler
│       ├── metrics.go         # Prometheus RED 指标（对齐 Grafana 预置总览看板）
│       ├── server.go          # 可切换 normal/slow-db/slow-cpu/lock-wait/error 故障注入端点
│       └── observability_test.go
└── cmd/
    ├── resilience-demo/       # 一键直观体验五大高可用模式（无需 Docker）
    └── obs-demo/              # 启动 :8080 业务服务 + 127.0.0.1:6060 pprof，对接 Jaeger/Prometheus/Grafana
```

---

## 2. 第一步：零依赖运行全量 `-race` 单元测试（无需 Docker）

打开 Windows PowerShell，进入本实验目录：

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab03-resilience-and-observability
go vet ./...
go test -v -race ./...
```

你将立刻验证：
- 令牌桶突发控制与过期 Key 内存清理；
- 三态熔断器 `CLOSED -> OPEN -> HALF-OPEN -> OPEN -> HALF-OPEN -> CLOSED` 完整状态机；
- 21 个并发请求仅回源 1 次且首请求取消不连坐其他 20 个正常用户；
- Full Jitter 退避重试遇 4xx 立即止损、遇 `ctx` 超时秒断；
- `errgroup` 并发扇出显著降低总 RT 且弱依赖失败自动降级；
- W3C `traceparent` 跨服务传承 + `slog` JSON 自动带 `trace_id` + Prometheus `/metrics` 指标防高基数验证。

---

## 3. 第二步：运行高可用五大模式一键演示（无需 Docker）

```powershell
go run ./cmd/resilience-demo
```

---

## 4. 第三步：可观测性三位一体 & 10 分钟慢接口 SOP 实战

### 模式 A：离线快速体验（无需启动 Docker）
直接把 OTel Span JSON 打印到终端，直观观察 `trace_id`、`parent_span_id`、各层 Span 耗时与 `slog` 日志的精确对应关系：

```powershell
# 终端 1：启动离线可观测演示服务（监听 :8080，pprof 独立监听 127.0.0.1:6060）
go run ./cmd/obs-demo -stdout

# 终端 2：触发正常请求与慢数据库故障请求
curl.exe -i "http://localhost:8080/api/checkout?mode=normal"
curl.exe -i "http://localhost:8080/api/checkout?mode=slow-db"
curl.exe "http://localhost:8080/metrics" | Select-String "http_request"
```

### 模式 B：完整对接本机 Docker 可观测四件套（强烈推荐！）
1. 先在 `infra/` 目录启动 `observability` Profile：
   ```powershell
   Set-Location E:\workspace\golangExpert\infra
   docker compose --profile observability up -d
   ```
2. 启动 `obs-demo`（默认自动向 `localhost:4317` 的 `gx-otel-collector` 上报 Trace，同时暴露 `:8080/metrics` 给 `gx-prometheus` 的 `stage2-demo` 任务自动抓取）：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab03-resilience-and-observability
   go run ./cmd/obs-demo
   ```
3. 在另一个 PowerShell 窗口批量触发不同故障模式：
   ```powershell
   1..15 | ForEach-Object { curl.exe -s "http://localhost:8080/api/checkout?mode=normal" | Out-Null }
   1..5  | ForEach-Object { curl.exe -s "http://localhost:8080/api/checkout?mode=slow-db" | Out-Null }
   1..5  | ForEach-Object { curl.exe -s "http://localhost:8080/api/checkout?mode=slow-cpu" | Out-Null }
   1..3  | ForEach-Object { curl.exe -s "http://localhost:8080/api/checkout?mode=error" | Out-Null }
   ```
4. 按 `04b` 中的 **《10 分钟慢接口排障 SOP》** 逐一打开：
   - **Grafana (`http://localhost:3000`)**：在首页 `golangExpert Local Overview` 看板中观察 `stage2-demo` 变绿、`HTTP Rate` 与 `HTTP P95 Latency` 飙升曲线；
   - **Jaeger (`http://localhost:16686`)**：Service 选择 `lab03-obs-demo`，点击耗时 > 200ms 的 Trace，一眼分辨究竟是 `postgres.INSERT orders` 慢（`slow-db`）还是 `app.SignAndFinalizeOrder` 慢（`slow-cpu`）；
   - **Go `pprof` (`http://127.0.0.1:6060/debug/pprof/`)**：对 `slow-cpu` 压测期间抓取 5 秒 CPU Profile，亲眼看到 `sha256` 成为火焰图头号热点！
