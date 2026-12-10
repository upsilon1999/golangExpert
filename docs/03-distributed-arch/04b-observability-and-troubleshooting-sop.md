# 04b — 可观测性三位一体（OTel / Prometheus / Grafana / Jaeger）与接口变慢 10 分钟排障 SOP

> **所属阶段**：Stage 3B — 分布式可观测性与证据化排障工程  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [04a — 高可用稳定性工程：限流、熔断、`singleflight`、退避重试与并发扇出](./04a-resilience-patterns.md)
> - [10b — `pprof` 与 `go tool trace` 全流程排障实战](../01-go-internals/10b-pprof-and-trace-troubleshooting.md)
> - [03c — PostgreSQL 百万级大表索引与慢查询调优专项](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md)
> - [`infra/README.md` — 本机 Docker 基础设施底座与可观测四件套操作指南](../../infra/README.md)  
> **下一里程碑**：`M2-T7` — 项目二 `FlashFlow V2` 分布式高并发演进版（全链路综合落地）  
> **配套实验**：[Mini-Lab 3 — 高可用稳定性工程与 OpenTelemetry 可观测性实战](./labs/lab03-resilience-and-observability/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够零基础讲透**可观测性三位一体（Metrics 指标、Traces 链路追踪、Logs 结构化日志）**各自的不可替代职责，并说清它们如何靠 **`trace_id`** 织成一张排障天网。
- [ ] 能够使用 **OpenTelemetry Go SDK** 接入 OTLP Collector（`:4317`），打通 **W3C `traceparent`** 跨服务传播与 `log/slog` 自动注入 `trace_id`/`span_id`。
- [ ] 能够按照 **RED（业务接口）** 与 **USE（系统资源）** 方法设计 Prometheus 指标，读懂 `histogram_quantile(0.95, ...)` 公式与预置 Grafana 看板，并彻底杜绝**高基数标签爆炸（Cardinality Explosion）**。
- [ ] 能够严格执行 **《接口变慢 10 分钟系统排障决策树（SOP）》**，面对真实线上慢接口不再“靠猜”，而是在 10 分钟内完成“复现 → Grafana 看宏观 → Jaeger 定层 → `pprof` / `EXPLAIN (ANALYZE, BUFFERS)` / `pg_locks` 抓根因 → 量化复测”闭环。

---

## 2. TS / Python 心智对照（告别靠 `console.log` 盲猜的时代）

> **一句话建立直觉**：做前端开发时，页面一卡，你顺手按下 **F12**——打开 **Network** 看哪个接口耗时最长、打开 **Performance** 看 JS 主线程火焰图、打开 **Console** 看报错日志。  
> 后端微服务没有浏览器 F12，**可观测性（Observability）就是后端分布式世界的“超级 F12”**！如果把线上故障排查比作去医院看病：
> - **Metrics（Prometheus + Grafana）** = **心电监护仪**：每秒实时跳动的血压、心率折线图（QPS、错误率、P95 延迟、Goroutine 数），负责**第一时间报警发现“病人发烧了”**；
> - **Traces（OpenTelemetry + Jaeger）** = **全身 CT 断层扫描**：把某一次慢请求横跨 Nginx → Go API → Redis → PostgreSQL → gRPC 的每一毫秒耗时画成瀑布火焰图，负责**30 秒精准定位“病灶在左肺还是右胃”**；
> - **Logs（`log/slog` JSON 结构化日志）** = **医生详细病历**：记录那一刻具体的 SQL 参数、报错栈、业务状态码，负责**还原现场每一处微观案情**！

| 排障动作 | 前端开发习惯（浏览器 F12） | 零基础后端常见反模式 | 资深 Go 架构师可观测性心智 |
| :--- | :--- | :--- | :--- |
| **发现接口变慢** | 刷新页面自己体感卡顿 | 等用户在群里骂才发现线上崩了 | **Prometheus + Grafana（Metrics）**：按 **RED** 指标持续监控 QPS、5xx 率与 **P95/P99 尾延迟**，超阈值自动告警 |
| **定位慢在哪一层** | F12 Network 瀑布图看 TTFB / 下载耗时 | 到处加 `fmt.Println(time.Since(start))` 重新发版猜 | **OpenTelemetry + Jaeger（Traces）**：拿慢请求的 `X-Trace-Id` 打开火焰图，一眼看清 Redis / PG / gRPC / App 谁占了 90% 时间 |
| **查看具体报错上下文** | Console 看堆栈与变量 | 纯文本 `log.Printf`，并发下 100 个请求日志搅成一锅粥 | **结构化 `slog` JSON + `trace_id`**：按 `trace_id` 精准过滤出同一请求在所有微服务的全部日志 |
| **深挖 CPU / 锁 / SQL 瓶颈** | Chrome Performance Flamegraph | 重启大法祈祷好起来 | Go 应用层用 **`pprof` / `trace`**，DB 层用 **`pg_stat_statements` + `EXPLAIN (ANALYZE, BUFFERS)` + `pg_locks`** 拿铁证 |

---

## 3. 核心原理深度剖析

### 3.1 可观测性三位一体全景数据流（对齐本仓库 `infra/`）

先看清我们本机 `infra/docker-compose.yml` 已经为你预装好的完整可观测性四件套是如何协作的：

```mermaid
flowchart LR
    subgraph GoApp["本机 Go 服务（如 lab03 obs-demo :8080 / FlashFlow :8082）"]
        OTelSDK["OTel Go SDK<br/>生成 Trace & Span"]
        Slog["log/slog JSON<br/>自动注入 trace_id / span_id"]
        PromExp["/metrics 端点<br/>RED 指标 + Go Runtime"]
        Pprof["127.0.0.1:6060<br/>独立隔离 pprof"]
    end

    subgraph Infra["Docker 可观测性底座（Profile: observability）"]
        Collector["OTel Collector<br/>localhost:4317 (gRPC)<br/>memory_limiter -> batch"]
        Jaeger["Jaeger<br/>UI: localhost:16686<br/>分布式火焰图查询"]
        Prom["Prometheus<br/>UI: localhost:9090<br/>每 5s 拉取 /metrics"]
        Grafana["Grafana<br/>UI: localhost:3000<br/>预置总览大盘"]
    end

    OTelSDK -- "Push (OTLP gRPC)" --> Collector
    Collector -- "jaeger:4317" --> Jaeger
    Collector -- "暴露 :8889" --> Prom
    Prom -. "Pull (host.docker.internal:8080/metrics)" .-> PromExp
    Prom --> Grafana
    Jaeger --> Grafana

    style GoApp fill:#e8f0fe,stroke:#1967d2
    style Infra fill:#e6f4ea,stroke:#1e8e3e
```

**三个零基础必须秒懂的设计决策**：
1. **为什么 Go 不直接连 Jaeger，而要经过 `OTel Collector`？**  
   **OpenTelemetry（简称 OTel）** 是云原生基金会（CNCF）统一全球的开放遥测标准。你的 Go 代码只面向标准 **OTLP（OpenTelemetry Protocol）** 把数据推给 `OTel Collector (:4317)`——将来无论公司把后端从 Jaeger 换成 Grafana Tempo、阿里云 SLS 还是 Datadog，**一行 Go 业务代码都不用改**，彻底避免厂商锁定（Vendor Lock-in）！
2. **Traces 用 Push（推），Prometheus Metrics 为什么用 Pull（拉）？**
   - 一次请求结束就产生几条瞬时 Span，适合客户端异步批量打包（`BatchSpanProcessor`）**Push** 出去；
   - Prometheus 则定期每 5 秒（生产常为 15s）主动来你的 `/metrics` **Pull（拉取）**当前数值快照：如果服务挂了拉不通，Prometheus 立刻自动把内置指标 `up` 置为 `0` 触发宕机告警，而且不用在每台 Go 机器上硬编码监控服务器地址！
3. **三大支柱如何打通闭环（三者绝不割裂）？**

| 支柱 | 底层存储形态 | 擅长回答什么问题？ | 绝对不能干什么？ |
| :--- | :--- | :--- | :--- |
| **Metrics（指标）** | 轻量数值时间序列（数字 + 极少量低基数标签） | “过去 15 分钟 QPS 是多少？P95 延迟是不是飙升了？内存有没有泄漏？” | **严禁放 `user_id`/`order_id`/完整 URL**（会触发高基数内存爆炸） |
| **Traces（链路）** | 树形结构 **Span（跨度）** 列表（带起止微秒时间戳） | “这个耗了 800ms 的请求，时间究竟花在了 Redis、PG 还是 Go 代码里？” | 不适合做全局大盘聚合统计，也不宜在高 QPS 生产全量 100% 采样 |
| **Logs（日志）** | 离散 JSON 文本事件记录 | “这个报错的 SQL 参数是什么？为什么业务判断库存不足？” | 严禁靠全量 `grep` 文本算 QPS/P99；严禁打印密码、JWT 原文、身份证等敏感隐私 |

---

### 3.2 OpenTelemetry Go SDK 与 W3C 跨进程链路追踪深度剖析

#### 3.2.1 零基础读懂 Trace、Span 与 W3C `traceparent`

把一次用户下单想象成一场 **4×100 米接力赛**：
- **Trace（整条链路）**：整场接力赛共享同一个全局唯一身份证号 **`TraceID`（32 位十六进制字符串）**，例如 `4bf92f3577b34da6a3ce929d0e0e4736`；
- **Span（单个跨度）**：每一棒选手跑的那一段（HTTP 入口、查 Redis、写 PG、调 gRPC）各自是一个 **Span**，拥有自己的 **`SpanID`（16 位十六进制）**、开始时间、结束时间、属性（Attributes）和错误事件，并且记住上一棒的 **`ParentSpanID`**；
- **W3C TraceContext（跨进程接力棒）**：当 `order-api` 通过 HTTP 或 gRPC 调用 `inventory-rpc` 时，OTel 传播器（Propagator）会自动在请求头里塞入一个全球标准 Header：
  ```text
  traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
               │  │                                │                │
            版本(00)   32位全局 TraceID          16位上游 SpanID   采样标志(01=已采样)
  ```
  下游服务入口中间件自动 `Extract` 这个 Header，接着同一个 `TraceID` 继续画子 Span——于是 Jaeger 就能把横跨 5 个微服务、1 个 MQ、2 个数据库的调用链天衣无缝地拼成一张完整的**瀑布火焰图**！

```text
Jaeger 瀑布火焰图直觉示例（单次 slow-db 请求总耗时 234ms，TraceID: 4bf92f3577b34da6a3ce929d0e0e4736）

时间轴(ms):  0ms        50ms       100ms      150ms      200ms      234ms
             ├──────────┼──────────┼──────────┼──────────┼──────────┤
GET /api/checkout         [██████████████████████████████████████████] 234ms (Root Span)
  ├─ redis.GET            [█] 4ms (2ms -> 6ms)
  ├─ postgres.INSERT        [██████████████████████████████████████] 220ms 🚨 (8ms -> 228ms, 占 94%!)
  └─ app.SignAndFinalize                                            [█] 4ms (229ms -> 233ms)
```

```mermaid
flowchart TD
    Root["Span 1 (Root, Server)<br/>GET /api/checkout — 234ms<br/>TraceID: 4bf92f..."]
    Root --> S2["Span 2 (Client)<br/>redis.GET product_cache — 4ms"]
    Root --> S3["Span 3 (Client) 🚨 瓶颈锁死!<br/>postgres.INSERT orders — 220ms"]
    Root --> S4["Span 4 (Internal)<br/>app.SignAndFinalizeOrder — 4ms"]

    style S3 fill:#fce8e6,stroke:#d93025
    style Root fill:#e8f0fe,stroke:#1967d2
```

一眼扫过去，根本不需要猜：**`postgres.INSERT orders` 红色长条独自吃掉了 `220ms / 234ms = 94%` 的耗时！** 3 秒钟就把排查方向锁定在了 PostgreSQL 层！

#### 3.2.2 生产级 OTel Go SDK 初始化与 `slog` 自动联动（摘自 `lab03`）

初始化 OTel 时有 **3 个新手最容易漏掉的生产关键点**（完整代码见 [lab03/internal/observability/telemetry.go](./labs/lab03-resilience-and-observability/internal/observability/telemetry.go) 与 [slog_trace.go](./labs/lab03-resilience-and-observability/internal/observability/slog_trace.go)）：
1. **必须使用 `WithBatcher`（异步批处理）**：绝不在生产用 `WithSyncer`（同步每条 Span 发一次网络请求会直接把接口拖慢几倍！`WithSyncer` 只用于单元测试）；
2. **优雅停机必须调用 `tp.Shutdown(flushCtx)`**：否则进程收到 `SIGTERM` 退出时，内存批次里最后 1 秒的崩溃报错 Span 直接丢在半路！
3. **用 `TraceContextHandler` 自动打通 `log/slog` ↔ Traces**：包装标准库 `slog.Handler`，在每次 `logger.InfoContext(ctx, ...)` 时自动从 `ctx` 抠出 `trace_id` 和 `span_id` 塞进 JSON 日志：

```go
// 核心节选自 lab03/internal/observability/slog_trace.go
func (h *TraceContextHandler) Handle(ctx context.Context, r slog.Record) error {
	spanCtx := trace.SpanContextFromContext(ctx)
	if spanCtx.IsValid() {
		clone := r.Clone() // 必须 Clone 遵守 slog.Handler 不可变约定
		clone.AddAttrs(
			slog.String("trace_id", spanCtx.TraceID().String()),
			slog.String("span_id", spanCtx.SpanID().String()),
		)
		return h.next.Handle(ctx, clone)
	}
	return h.next.Handle(ctx, r)
}
```

同时在 HTTP 响应头里顺手加一行 `w.Header().Set("X-Trace-Id", sc.TraceID().String())`——以后测试同学或前端只要反馈“接口慢/报错了”，把 F12 里看到的 `X-Trace-Id` 发给你，你 5 秒就能在 Jaeger 和日志平台精准还原整条现场！

---

### 3.3 Prometheus 指标设计（RED / USE）与 Grafana 看板精解

#### 3.3.1 零基础掌握 Prometheus 四大指标类型

| 类型 | 特点与直觉类比 | 典型 Go 指标示例 | 常用 PromQL 搭配 |
| :--- | :--- | :--- | :--- |
| **Counter（计数器）** | **只增不减**（重启才归零），像汽车总里程表 | `http_requests_total`、`orders_created_total` | 永远套 `rate(x[1m])` 算每秒速率（QPS），不直接看总值 |
| **Gauge（仪表盘）** | **可升可降**，像汽车实时速度表或油箱液位 | `go_goroutines`、`go_memstats_heap_alloc_bytes`、`http_requests_in_flight` | 直接画折线图观察水位与斜率 |
| **Histogram（直方图）** | 客户端按预设耗时区间桶（`le="0.01"`、`le="0.05"`...）累加计数 | `http_request_duration_seconds_bucket` | **生产测 P95/P99 首选！** 可跨多台实例精确 `sum by (le)` 再算分位数 |
| **Summary（摘要）** | 客户端本地直接算好分位数（如 `quantile="0.99"`） | 较少用于跨实例 HTTP 延迟 | **致命局限：不可跨多实例聚合！**（5 台机器的 P99 求平均值在数学上完全错误！） |

#### 3.3.2 黄金监控方法论：RED vs USE

面对几十个可监控数字不知道看啥？记住工业界两大经典口诀：
- **面向微服务业务接口 → 看 RED 方法**（我们 Grafana 预置面板的核心！）：
  - **R（Rate 吞吐量）**：每秒请求数 QPS —— `sum by (job) (rate(http_requests_total[1m]))`
  - **E（Errors 错误率）**：5xx 报错占比 —— `sum(rate(http_requests_total{status=~"5.."}[1m])) / sum(rate(http_requests_total[1m]))`
  - **D（Duration 延迟分布）**：P50 / P95 / P99 响应耗时（绝不只看平均耗时 Mean！）
- **面向底层资源（CPU / 内存 / 连接池 / 磁盘 / MQ 队列）→ 看 USE 方法**：
  - **U（Utilization 利用率）**：CPU 忙了百分之多少？PG 连接池 `AcquiredConns / MaxConns` 占了多少？
  - **S（Saturation 饱和排队度）**：等待拿数据库连接的协程排了多长队？Redpanda **Consumer Lag** 堆积了多少条？
  - **E（Errors 资源错误数）**：OOMKill、TCP 重传、磁盘 I/O 报错次数。

#### 3.3.3 逐字拆解你将在 Grafana 里天天见的 P95 PromQL 公式

打开 `infra/grafana/provisioning/dashboards/json/golang-expert-overview.json`，第 5 号面板的 PromQL 正是：

```promql
histogram_quantile(0.95, sum by (le, job) (rate(http_request_duration_seconds_bucket[1m])))
```

别被这一串括号吓到，从内向外 3 层秒懂：
1. **`rate(http_request_duration_seconds_bucket[1m])`**：计算过去 1 分钟内，每个耗时桶（`le="0.005"` 表示 `<=5ms`，`le="0.1"` 表示 `<=100ms`，`le="+Inf"` 表示全部请求）**每秒新增了多少请求**（提示：时间窗口 `[1m]` 至少应为 `scrape_interval` 的 4 倍以上，本机抓取间隔为 `5s`，`1m` 足够平滑且灵敏）；
2. **`sum by (le, job) (...)`**：把同一个服务（`job`）的多个副本实例和不同 `method/route` 的相同 `le` 桶加总在一起，**必须保留 `le`（Less than or Equal）标签**，否则分位数函数没法算！
3. **`histogram_quantile(0.95, ...)`**：在累加柱状图里找到“刚好覆盖了 95% 请求”的那个桶，再在该桶的上下边界之间按比例估算（线性插值）出 **P95 延迟（秒）**！

#### 3.3.4 必须刻在 DNA 里的红线：高基数标签爆炸（Cardinality Explosion）

初学者写 Prometheus 指标最常犯的灭顶之灾，就是把动态高基数字段塞进 Label：

```go
// ❌ 毁灭级错误：把真实路径 r.URL.Path（如 /api/orders/100001, /api/orders/100002）或 user_id 当 Label！
httpRequestsTotal.WithLabelValues(r.Method, r.URL.Path, userID).Inc()
```

**算一笔直观的账**：Prometheus 会为**每一组独一无二的标签值组合**在内存和磁盘里创建一条独立的 Time Series（时间序列）。如果你有 100 万个订单 ID，上面这一行代码就会瞬间造出 **100 万条时间序列**（每条消耗几 KB 内存），10 分钟内直接把 Prometheus 容器打到 OOM 崩溃，全公司监控一起失明！

**铁律**：Prometheus Label 的每个维度取值基数（Cardinality）必须**有限且可枚举（通常 `< 50`）**——只放 `method`（4 种）、路由模板 `route`（如 `"/api/orders/{id}"`，20 种）、状态码 `status`（如 `200`/`400`/`500`）。**具体 `user_id` / `order_id` 永远只放进 Trace Attributes 和 `slog` JSON 日志里！**

---

### 3.4 实战圣经：《接口变慢 10 分钟系统排障决策树（SOP）》

真实工作中最值钱的能力，不是背八股文，而是当老板在群里喊 **“下单接口怎么突然从 20ms 变成 2 秒了？！”** 时，你能够冷静打开控制台，**在 10 分钟内按证据链一步步精准锁死根因！**

请保存好下面这张完整的 **10 分钟系统排障决策树**：

```mermaid
flowchart TD
    Start["🚨 报警/反馈：核心接口变慢或超时"] --> S1["【第 0~2 分钟】量化复现与定范围<br/>GoPulse/curl.exe 实测 RT + 拿 X-Trace-Id<br/>区分：单接口慢 vs 全站慢？均值慢 vs 仅 P99 慢？"]

    S1 --> S2["【第 2~4 分钟】Grafana 宏观扫描（RED + Runtime）<br/>检查：QPS 是否突增？5xx 率？<br/>go_goroutines 是否持续 45° 上涨？Heap 内存是否锯齿飙升？"]

    S2 --> S3["【第 4~6 分钟】Jaeger 全链路火焰图精准定层<br/>按 X-Trace-Id 或 Min Duration > 200ms 检索慢 Trace<br/>肉眼看哪一层 Span 吃掉 80%+ 耗时！"]

    S3 --> B_App["分支 A：Go 应用层 Span 极长<br/>或 Span 间出现诡异大段空白 Gap"]
    S3 --> B_DB["分支 B：PostgreSQL Span 极长"]
    S3 --> B_Cache["分支 C：Redis Span 极长"]
    S3 --> B_Down["分支 D：下游 gRPC / HTTP / MQ 慢"]

    B_App --> D_App["【第 6~9 分钟】Go 深度剖析<br/>1. pprof CPU 火焰图（热循环/正则/JSON）<br/>2. pprof Heap（-alloc_space 查 GC 压力）<br/>3. pprof Mutex / Goroutine（查全局锁排队与泄漏）<br/>4. go tool trace（查 STW 与 P 调度饥饿）"]

    B_DB --> D_DB["【第 6~9 分钟】PG 数据库三板斧<br/>1. pg_stat_statements 按 total_exec_time 查 Top 慢 SQL<br/>2. EXPLAIN (ANALYZE, BUFFERS) 查 Seq Scan/深分页/回表<br/>3. pg_stat_activity + pg_locks 查行锁等待链与长事务"]

    B_Cache --> D_Cache["【第 6~9 分钟】Redis 诊断<br/>1. redis-cli SLOWLOG GET 10（抓 KEYS */大集合）<br/>2. redis-cli --bigkeys（抓 BigKey）<br/>3. 核查缓存击穿/雪崩与连接池耗尽"]

    B_Down --> D_Down["【第 6~9 分钟】下游与 MQ 诊断<br/>1. 下钻下游服务的 Jaeger 子 Trace<br/>2. Redpanda Console (:8085) 查 Consumer Lag 堆积<br/>3. 检查是否缺失熔断/超时级联或触发重试风暴"]

    D_App --> S5["【第 9~10 分钟】修复 + 同参数量化复测<br/>同硬件同压测参数验证 P50/P95/P99 与 Buffers 改善<br/>沉淀复盘报告并补入监控告警 / 回归单测 ✅"]
    D_DB --> S5
    D_Cache --> S5
    D_Down --> S5

    style Start fill:#fce8e6,stroke:#d93025
    style S3 fill:#fef7e0,stroke:#f9ab00
    style S5 fill:#e6f4ea,stroke:#1e8e3e
```

#### 第 6~9 分钟“实战工具命令速查卡”（可直接复制执行）

1. **分支 A：Go 应用层 `pprof` 定位（端口独立隔离在 `127.0.0.1:6060`）**：
   ```powershell
   # 1. 采集 10 秒 CPU 火焰图并交互查看 Top 热点函数
   go tool pprof -top http://127.0.0.1:6060/debug/pprof/profile?seconds=10

   # 2. 查看当前存活 Goroutine 调用栈聚类（快速揪出死等锁/泄漏协程）
   curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1"

   # 3. 排查高频 GC 分配热点（alloc_space）或内存泄漏（inuse_space）
   go tool pprof -top -alloc_space http://127.0.0.1:6060/debug/pprof/heap
   ```
   > **排障老司机秘诀（Jaeger 空白 Gap 现象）**：如果在 Jaeger 火焰图里看到父 Span 总共花了 `500ms`，但里面所有的子 Span（Redis 4ms + PG 10ms）加起来才 `14ms`，中间空了整整 `486ms`！99% 是以下四种原因之一：**① 全局 `sync.Mutex` 锁竞争排队**、**② `pgxpool` 连接池耗尽在干等拿连接**、**③ 疯狂分配内存引发高频 GC Mark Assist / STW**、**④ 机器 CPU 被容器限额强制降频（CPU Throttling，即容器 CPU 配额用完后被 Linux 调度器强行暂停时间片）**！此时立刻切到 `pprof` / `go tool trace` 一抓一个准！

2. **分支 B：PostgreSQL 层三板斧 SQL（对着 `gx-postgres` 就能跑）**：
   ```sql
   -- 第 1 斧：按累计总耗时抓出把 DB CPU 吃干的 Top 5 慢 SQL
   SELECT calls,
          round(total_exec_time::numeric, 1) AS total_ms,
          round(mean_exec_time::numeric, 2)  AS mean_ms,
          rows,
          left(query, 100) AS sql_preview
   FROM pg_stat_statements
   ORDER BY total_exec_time DESC
   LIMIT 5;

   -- 第 2 斧：对定位到的 SQL 跑执行计划（盯死 Seq Scan、Rows Removed by Filter 和 Buffers 页数）
   EXPLAIN (ANALYZE, BUFFERS)
   SELECT id, status, total_cents FROM orders WHERE user_id = 42 ORDER BY created_at DESC LIMIT 20;

   -- 第 3 斧：排查谁把谁锁住了（行锁等待链 + 僵尸长事务 idle in transaction）
   SELECT pid,
          state,
          wait_event_type,
          wait_event,
          now() - xact_start AS xact_duration,
          pg_blocking_pids(pid) AS blocked_by_pids,
          left(query, 80) AS query_preview
   FROM pg_stat_activity
   WHERE state <> 'idle'
   ORDER BY xact_start ASC;
   ```

3. **分支 C：Redis 层速查命令**：
   ```powershell
   # 查看耗时最长的 10 条慢命令（排查是否有人误敲了 KEYS * 或超大 HGETALL）
   docker exec -it gx-redis redis-cli SLOWLOG GET 10
   # 扫描潜在 BigKey
   docker exec -it gx-redis redis-cli --bigkeys
   ```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：把动态 ID / 原始 URL 路径放进 Prometheus Label（监控反杀）
- **❌ 错误写法**：
  ```go
  // r.URL.Path 是 "/api/orders/8829103"，每来一个新订单就爆炸出一条新时序！
  reqCounter.WithLabelValues(r.Method, r.URL.Path, status).Inc()
  ```
- **✅ 正确写法**：始终传入**静态路由模板**（如 Gin 的 `c.FullPath()` 或标准库显式传入 `"/api/orders/{id}"`）；具体订单号只记入 Span Attributes 与 `slog` 日志。

### 坑 2：跨进程调用忘记配置 Propagator，Trace 断成两截
- **❌ 错误写法**：初始化 OTel 时只调了 `otel.SetTracerProvider(tp)`，忘了调 `otel.SetTextMapPropagator(propagation.TraceContext{})`——结果 `order-api` 和 `inventory-rpc` 各自生成两个毫无关系的 `TraceID`，在 Jaeger 里完全串不起来！
- **✅ 正确写法**：初始化阶段必须同时注册 `TracerProvider` 与 `TraceContext` 传播器，并在入站中间件 `Extract`、出站 HTTP/gRPC Client `Inject`。

### 坑 3：生产高并发开 `AlwaysSample()` 全量采样把带宽和 Jaeger 打爆
- **❌ 错误写法**：线上 10,000 QPS 服务直接写 `sdktrace.WithSampler(sdktrace.AlwaysSample())`，每秒产出 50,000 条 Span，遥测网络流量比业务流量还大，OTel Collector 瞬间 OOM 丢包！
- **✅ 正确写法**：本地学习用 `1.0` 全量方便观察；线上生产使用 **`sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.05))`**（头部 5% 采样，且子服务遵循父节点采样决定保证不断链），或者在 OTel Collector 配置 **尾部采样（Tail-Based Sampling）**——正常快请求只留 1%，但**所有 5xx 报错和耗时 > 500ms 的慢请求 100% 全部保留**！

### 坑 4：优雅停机漏调 `tp.Shutdown(ctx)`，丢失关键崩溃链路
- **❌ 错误写法**：`main()` 退出直接结束进程，后台 Batch 缓冲队列里还攒着最后几百毫秒的故障 Span 未发出，导致事故发生前最关键的那 1 秒在 Jaeger 里一片空白。
- **✅ 正确写法**：在 `main()` 停机收尾阶段，先 `apiSrv.Shutdown` 排空在途 HTTP 请求，再以独立带超时的 `flushCtx` 调用 `tp.Shutdown(flushCtx)` 把剩余 Span 彻底刷出。

### 坑 5：用 `import _ "net/http/pprof"` 把剖析接口暴露在公网业务端口
- **❌ 错误写法**：顺手加了一行匿名导入且用 `http.DefaultServeMux` 监听 `:8080`，黑客直接访问公网 `/debug/pprof/profile?seconds=60` 就能低成本把你服务器打成 CPU 100% DoS，甚至偷走堆栈与环境变量信息！
- **✅ 正确写法**：参考 `lab03/cmd/obs-demo/main.go`，为 `pprof` 创建独立 `http.NewServeMux()` 并严格仅监听 **`127.0.0.1:6060`**（或 K8s 仅内网可达端口）。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：可观测性落地的成本与权衡

| 决策维度 | 方案 A | 方案 B | 架构师权衡建议 |
| :--- | :--- | :--- | :--- |
| **自建 vs 云托管 APM** | 自建 **OTel + Prometheus + Grafana + Jaeger/Tempo** | 商业托管**应用性能监控平台（APM，Application Performance Monitoring）**（Datadog / 阿里云 ARMS / Honeycomb） | 中小团队/学习阶段用开源 OTel 全家桶可控、零锁定；百人以上高增速业务若缺专职**站点可靠性工程师（SRE，Site Reliability Engineer）**维护时序存储，可用托管服务换人力，但**代码侧坚持只接 OTel 标准 SDK** |
| **头部采样 vs 尾部采样** | **Head Sampling**（入口按固定 5% 概率采样） | **Tail Sampling**（Collector 收齐整条链后再决定是否保留错误/慢 Trace） | 头部采样零额外内存开销但可能漏掉偶发慢请求；尾部采样能 100% 保留慢/错链路，但需 Collector 按 `TraceID` 做一致性哈希路由且吃内存，适合中大型集群 |
| **日志级别与成本** | 全链路狂打 `DEBUG` 同步日志 | 正常请求打精简 `INFO` 访问摘要，异常打 `ERROR` + 完整根因与 `trace_id` | 高并发下过度打日志本身就会造成严重的磁盘 I/O 与字符串序列化 CPU 开销，反而成为接口变慢的元凶！ |

### 5.2 AI 生成可观测性代码审查哨兵

> 如果你让 AI 给你加 Prometheus / OpenTelemetry / `slog` 监控埋点，**Review 时必须重点盯防以下 5 个高频隐蔽 Bug**：
> 1. **Prometheus 高基数雷区**：扫描所有 `.WithLabelValues(...)` 调用——一旦出现 `r.URL.Path`、`r.RequestURI`、`userID`、`orderID`、`clientIP`、`err.Error()`，立刻否决！
> 2. **Span 泄漏（忘记 `defer span.End()`）**：AI 在多分支 `if err != nil { return }` 的函数里经常把 `span.End()` 写在函数末尾而不是紧跟 `tracer.Start` 之后 `defer span.End()`，导致出错分支的 Span 永远不结束、内存泄漏且 Jaeger 里看不到报错！
> 3. **OTel 忘记设置 `SetTextMapPropagator` 或使用过时的 `otlp` / `jaeger` 旧直连包**：OpenTelemetry 官方早已废弃直接写死 `go.opentelemetry.io/otel/exporters/jaeger`，必须统一走标准 **`otlptracegrpc` / `otlptracehttp`** 发往 OTel Collector！
> 4. **Prometheus 误用全局 `DefaultRegisterer` 且指标名不规范**：检查耗时指标是否以 `_seconds` 结尾（Prometheus 官方约定基准单位为秒而非毫秒）、计数指标是否以 `_total` 结尾、自定义 `Registry` 避免测试间重复注册 `panic`。
> 5. **`slog` 没用 `*Context` 版本**：即使包装好了 `TraceContextHandler`，如果业务代码写的是 `logger.Info("msg")` 而不是 **`logger.InfoContext(ctx, "msg")`**，传入 Handler 的是空的 `context.Background()`，日志里依然没有 `trace_id`！

---

## 6. 动手实验（Hands-on）：亲手演练 10 分钟排障 SOP

在 **[Mini-Lab 3 (`lab03-resilience-and-observability`)](./labs/lab03-resilience-and-observability/README.md)** 中，我们为你准备了一台内置多种慢故障开关的完整可观测演示服务 `obs-demo`。

### 步骤 1：先跑自动化三位一体联动测试（无需 Docker，5 秒验收）

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab03-resilience-and-observability
go test -v -race ./internal/observability/...
```
你会看到测试用内存 Exporter 完整验证了：**上游 W3C `traceparent` 零断链传承 → 4 层完整 Span 树 → `slog` JSON 自动附带同款 `trace_id` → `/metrics` 精准输出 RED 指标且拦截了高基数参数泄露！**

### 步骤 2：完整启动 Docker 可观测性栈，亲手抓出 3 种慢故障！（强烈推荐）

1. **启动本机可观测性四件套**（若还未启动）：
   ```powershell
   Set-Location E:\workspace\golangExpert\infra
   docker compose --profile observability up -d
   ```
2. **启动 `obs-demo` 演示服务**（监听 `:8080`，与 `infra/prometheus/prometheus.yml` 中的 `stage2-demo` 自动对接；无 Docker 时可加 `-stdout` 参数离线观察）：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab03-resilience-and-observability
   go run ./cmd/obs-demo
   ```
3. **打开第二个 PowerShell 窗口，依次注入正常流量与 3 种故障**：
   ```powershell
   # 1. 正常基线（耗时 ~16ms）
   curl.exe -i "http://localhost:8080/api/checkout?mode=normal"

   # 2. 注入故障 A：慢数据库查询（耗时 ~230ms）
   curl.exe -i "http://localhost:8080/api/checkout?mode=slow-db"

   # 3. 注入故障 B：Go 应用层 CPU 热点（循环 SHA256 计算）
   1..10 | ForEach-Object { curl.exe -s "http://localhost:8080/api/checkout?mode=slow-cpu" | Out-Null }

   # 4. 注入故障 C：数据库死锁报错（HTTP 500 + Span 标红）
   curl.exe -i "http://localhost:8080/api/checkout?mode=error"
   ```
4. **严格按《10 分钟排障 SOP》完成三屏联动取证**：
   - **看大盘（Grafana）**：打开 [http://localhost:3000](http://localhost:3000)（`admin/admin`），在首页 `golangExpert Local Overview` 看到 `stage2-demo` 变绿、`HTTP Rate` 上升且 `HTTP P95 Latency` 明显跳起；
   - **定故障层（Jaeger）**：打开 [http://localhost:16686](http://localhost:16686)，Service 选择 `lab03-obs-demo` 点击 **Find Traces**：
     - 点开 `slow-db` 的 Trace：亲眼看到 **`postgres.INSERT orders`** 占了绝大部分时间；
     - 点开 `slow-cpu` 的 Trace：亲眼看到耗时转移到了 **`app.SignAndFinalizeOrder`**；
     - 点开 `error` 的 Trace：亲眼看到红色感叹号标出的 `pq: deadlock detected (SQLSTATE 40P01)`，且复制它的 `TraceID` 回终端 `slog` JSON 日志里能 100% 精准匹配到同一条报错日志！
   - **抓应用热点（`pprof`）**：循环请求 `slow-cpu` 期间，执行 `go tool pprof -top http://127.0.0.1:6060/debug/pprof/profile?seconds=5`，确认能直接揪出 `sha256` CPU 热点！

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障推演题（神秘空白 Gap）**：某核心下单接口 P99 突然从 `30ms` 飙升到 `1200ms`。你打开 Jaeger 查了一条 `1200ms` 的慢 Trace，却发现：`redis.GET` 只用了 `2ms`，`postgres.INSERT` 只用了 `15ms`，总计业务子 Span 才 `17ms`，但根 Span `POST /api/orders` 却在进入 `postgres.INSERT` 之前空等了整整 `1180ms`！请按 SOP 推测最可能的 3 个根因，并写出你接下来 2 分钟内要跑的诊断命令/查询。
2. **指标设计题（高基数治理）**：某同事想在 Grafana 里看“哪几个大客户的接口最慢”，于是提议给 `http_request_duration_seconds` 加上 `tenant_id` 标签（全站目前有 50,000 个租户）。作为资深架构师，你会批准这个 PR 吗？如果业务确实需要排查大客户慢请求，正确的可观测性架构方案是什么？
3. **采样与排障矛盾题**：你的生产集群为了省钱把 OpenTelemetry 采样率调成了 `1%`（头部随机采样），结果某天大客户投诉“刚刚下午 3:02 有一笔转账报错 500 了”，你去 Jaeger 搜对应的 `X-Trace-Id` 竟然查不到！该如何用成本可控的方式彻底解决“正常流量低采样，但异常/慢请求绝不漏网”的矛盾？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **神秘空白 Gap 排障思路**：
   - **最可能的 3 个根因**：
     1. **`pgxpool` 数据库连接池耗尽排队**：真正执行 SQL 只要 15ms，但在 `pool.Acquire(ctx)` 门口排了 1180ms 的队（如果 Span 只包在 SQL 执行上而没包在取连接上，就会表现为子 Span 之前的巨大空白！）；
     2. **Go 进程内全局粗粒度 `sync.Mutex` 锁竞争**：所有并发请求都在等同一把锁释放（类似 `obs-demo?mode=lock-wait`）；
     3. **高频堆分配触发 GC STW / Mark Assist 或容器 CPU Throttling**。
   - **接下来 2 分钟动作**：① 看 `pgxpool` 监控指标（`AcquiredConns` 是否顶满 `MaxConns`、`EmptyAcquireCount` 是否飙升）；② 立刻抓 10 秒 `pprof` Mutex / Goroutine 栈（`/debug/pprof/goroutine?debug=1`），若发现几百个协程卡在 `sync.(*Mutex).Lock` 或 `pgxpool.(*Pool).Acquire`，瞬间破案！
2. **50,000 个 `tenant_id` 高基数治理**：
   - **绝对拒绝批准！** `50,000 租户 × 10 个路由 × 10 个直方图桶 = 5,000,000` 条时间序列，瞬间炸垮 Prometheus！
   - **正确解法**：
     1. **指标分层（Tiering）**：Prometheus Label 里绝不放 `tenant_id`，最多只放低基数的 `tenant_tier`（如 `vip` / `pro` / `free` 仅 3 个值）；
     2. **微观下钻靠 Traces + Logs**：把 `tenant_id` 作为 **Span Attribute** 和 **`slog` JSON 字段**记录。平时看 Grafana 监控 `vip` 分层 P99，一旦告警，直接去 Jaeger / 日志系统按 `tenant_id` 精确筛选慢请求和 Top 客户排行！
3. **解决低采样漏掉关键报错的方法**：
   - **方案一（架构级标准解法：Tail-Based Sampling 尾部采样）**：在 `OTel Collector` 部署 `tail_sampling` 处理器——所有请求先把完整 Trace 发到 Collector 内存暂存几秒，Collector 等整条链路结束后再做决策：**凡是 `status == ERROR` 或 `latency > 500ms` 的 Trace 100% 保留入库 Jaeger，其余正常快请求仅保留 1%**！
   - **方案二（低成本补充兜底）**：哪怕某个请求没被 Trace 采样，**`slog` 结构化错误日志是 100% 落盘的**，且每条日志依然自带 `trace_id`、错误栈与耗时详情；同时对外 API 可支持调试开关（如仅内部鉴权通过的诊断头强制 `traceparent` 末位为 `-01` 触发全链强制采样复现）。

</details>
