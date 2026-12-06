# GoPulse 架构设计与关键代码导读

> **所属项目**：`projects/01-gopulse`（Stage 1 结业实战项目）  
> **建议阅读时长**：1.5 ~ 2 小时（建议边看本文边在 IDE 中对照源码单步跳转）  
> **前置阅读**：
> - [05 — Goroutine 与 GMP 调度模型](../../../docs/01-go-internals/05-goroutine-and-gmp-scheduler.md)
> - [06b — 四大工程并发模式与 Worker Pool](../../../docs/01-go-internals/06b-concurrency-patterns-and-worker-pool.md)
> - [07 — 共享内存竞态与 `sync` 原语](../../../docs/01-go-internals/07-sync-primitives-and-memory-model.md)
> - [08 — `context.Context` 树形取消与零泄漏铁律](../../../docs/01-go-internals/08-context-propagation-and-lifecycle.md)
> - [10b — `pprof` 与 `trace` 性能排查闭环](../../../docs/01-go-internals/10b-pprof-and-trace-troubleshooting.md)

---

## 1. 学习目标（读完本篇并结合源码，你能做到什么？）

- [ ] 能够讲清 GoPulse **三段式并发流水线**（`Dispatcher → Worker Pool → Aggregator`）的通道所有权划分，并说明为什么在按下 `Ctrl+C` 时既不会死锁、也不会触发 `send on closed channel` Panic、更不会泄漏任何 Goroutine。
- [ ] 能够从零推导出**纯手写令牌桶限速器（Token Bucket）**的“惰性补充 + 锁外等待 + 取消退还”并发算法，避免“持锁 `Sleep`”和“`time.After` 定时器泄漏”两大坑。
- [ ] 能够解释 Go `http.Transport` 的连接池复用机制（`MaxIdleConnsPerHost` 与 `resp.Body` 排空铁律），并定位 Windows/Linux 下的临时端口耗尽（`TIME_WAIT` 风暴）故障。
- [ ] 能够理解尾延迟分位数（`P50 / P90 / P95 / P99`）、有界蓄水池采样（Reservoir Sampling）以及 `sync.Pool` 对象所有权转移契约。
- [ ] 能够独立审核 AI 生成的高并发 Go 压测/爬虫类代码，精准揪出并发失控、连接池误用与统计竞态隐患。

---

## 2. TS / Python 心智对照：为什么写压测工具时 Go 的并发架构截然不同？

> **一句话建立直觉**：在 Node.js 中你习惯用 `Promise.all(tasks)` 一次性抛出大量异步请求，依赖单线程 Event Loop 调度；而在 Go 后端工程中，面对高并发压测，必须用 **固定大小的 Worker Pool 施加显式背压（Backpressure）+ 可复用 TCP 连接池 + 树形 Context 取消**，把 CPU、内存和 Socket 句柄牢牢锁在可控边界内。

| 维度 | TypeScript / Node.js 直觉 | Python (`asyncio`) 直觉 | Go (`GoPulse` 架构心智) |
| :--- | :--- | :--- | :--- |
| **高并发调度** | 单线程 Event Loop；`Promise.all` 若不限流，瞬间创建数万个未完成 Promise 打爆内存 | `asyncio.Semaphore` 限并发，但 JSON/统计计算仍受单核 GIL 约束 | **GMP 多核调度 + 固定 `N` 个 Worker Goroutine**，HTTP I/O 与延迟聚合天然利用多核 CPU |
| **HTTP 连接复用** | 浏览器 / `undici` 往往默默帮你管理底层池，很少手动关心 Body 读完与否 | `aiohttp.ClientSession` 需用 `async with` 复用 | 必须**全局复用一个 `*http.Client`**，调大 `MaxIdleConnsPerHost`，并**显式排空 `resp.Body` 到 EOF（End of File，流结束标记）** |
| **取消与中断** | `AbortController` + 手动透传 `signal` | `task.cancel()` 抛 `CancelledError` | `signal.NotifyContext` 监听 `SIGINT/SIGTERM`，经 `context.Context` 树形级联中断全部在途网络 I/O |
| **统计与内存** | 收集所有耗时到 `number[]`，大压测时 GC 停顿明显 | 列表存耗时，容易 OOM | **单协程 Aggregator + `sync.Pool` 复用对象 + 有界蓄水池采样**，长时压测内存严格封顶 |
| **依赖解耦** | 靠 Duck Typing 或 Mock 模块库（`jest.mock`） | `unittest.mock.patch` 猴子补丁 | **消费方定义极小接口**（如 `engine.RequestDoer` 仅 1 个 `Do` 方法），零框架实现确定性单元测试 |

---

## 3. 全局架构与模块依赖边界

GoPulse 严格遵守**纯 Go 标准库、零第三方依赖、单向分层依赖**原则，没有任何包循环依赖（Circular Dependency）：

```mermaid
flowchart LR
    CLI["cmd/gopulse<br/>CLI 参数解析 / 信号监听 / pprof"] --> Engine["internal/engine<br/>压测调度器与并发流水线"]
    CLI --> Monitor["internal/monitor<br/>巡检状态机与告警防抖"]
    CLI --> Client["internal/client<br/>调优 http.Transport 连接池"]
    CLI --> Report["internal/report<br/>终端表格 / JSON 报告渲染"]

    Engine --> Limiter["internal/limiter<br/>纯手写令牌桶限速器"]
    Engine --> Metrics["internal/metrics<br/>并发安全聚合 / 分位数 / sync.Pool"]
    Engine -. "消费方小接口 RequestDoer" .-> Client
    Monitor -. "消费方小接口 RequestDoer" .-> Client
    Report --> Metrics
    Report --> Monitor
```

### 各模块职责一览

| 包路径 | 核心职责 | 对应 Stage 1 核心知识点 |
| :--- | :--- | :--- |
| [`cmd/gopulse/main.go`](../cmd/gopulse/main.go) | CLI 参数解析、`load`/`monitor` 子命令、监听 `Ctrl+C`、`127.0.0.1:6060` 安全独立 `pprof` 端点 | `flag.Value` 自定义参数、`signal.NotifyContext`、独立 `ServeMux` 安全规范 |
| [`cmd/mocktarget/main.go`](../cmd/mocktarget/main.go) | 零依赖本地靶机（`/work`、`/flaky`、`/health`、`/echo`），让学员零外网完成全部实验 | Go 1.22+ `http.ServeMux` 路由、`atomic.Bool/Int64`、优雅停机 |
| [`internal/client/client.go`](../internal/client/client.go) | 封装调优版 `*http.Client` 与 `*http.Transport`，支持对比实验开关（关闭 Keep-Alive / 不排空 Body） | TCP 连接池、`context.WithTimeout`、`io.Copy(io.Discard, resp.Body)` |
| [`internal/limiter/limiter.go`](../internal/limiter/limiter.go) | 纯手写并发安全令牌桶限速器（QPS 匀速控制 + Context 取消退还令牌） | 细粒度 `sync.Mutex`、`time.NewTimer` 防泄漏、可注入时钟测试 |
| [`internal/engine/engine.go`](../internal/engine/engine.go) | 三段式并发流水线编排与零泄漏优雅收尾 | Worker Pool、Channel 所有权“谁写谁关”、双层 Context 区分正常超时与人工中断 |
| [`internal/metrics/metrics.go`](../internal/metrics/metrics.go) | 延迟分位数（P50/P90/P95/P99）、直方图、错误分类、`ResultPool` 对象复用 | `sync.Pool`、`Reset()` 纪律、蓄水池采样、`errors.Is`/`errors.As` |
| [`internal/monitor/monitor.go`](../internal/monitor/monitor.go) | 周期健康探活与三态告警防抖状态机（`HEALTHY / DEGRADED / ALERTING`） | `time.NewTicker`、`Observer` 回调解耦、有限状态机设计 |
| [`internal/report/report.go`](../internal/report/report.go) | 终端 ASCII 直方图/对齐报告与 JSON 序列化输出 | `strings.Builder`、`encoding/json`、`slices.Sort` 确定性排序 |

---

## 4. 核心机制深度剖析（五大关键源码导读）

### 4.1 三段式并发流水线与“零死锁/零泄漏”优雅停机（`internal/engine`）

初学者最容易把并发压测写成“开 N 个协程自己循环抢计数器”，或者乱关 Channel 导致 `panic: send on closed channel`。GoPulse 在 [`internal/engine/engine.go`](../internal/engine/engine.go) 中采用工业界最稳健的 **单向三段流水线**：

```mermaid
sequenceDiagram
    autonumber
    participant Main as 主流程 / Dispatcher
    participant Jobs as jobs chan (容量=C)
    participant Workers as N 个 Worker Goroutines
    participant Results as results chan (容量=2C)
    participant Agg as 单协程 Aggregator

    Note over Main,Agg: 启动阶段：自下游向上游启动，确保随时有消费者接盘
    Main->>Agg: go 启动 Aggregator（for range results）
    Main->>Workers: go 启动 N 个 Worker（for range jobs）

    loop 直到发满 -n 次，或 runCtx 结束（-d 到期 / Ctrl+C）
        Main->>Main: 先检查 runCtx.Err()，再 Limiter.Wait(runCtx)
        Main->>Jobs: 发送 1 个任务令牌（select 监听 runCtx.Done）
        Jobs->>Workers: 空闲 Worker 领取任务并执行 HTTP 请求
        Workers->>Results: Acquire(*Result) 写入指标后送入 results
        Results->>Agg: Aggregator 累加指标并 Release(*Result) 回对象池
    end

    Note over Main,Agg: 优雅停机阶段：严格按“谁写谁关”拓扑顺序排空
    Main->>Jobs: defer close(jobs)（唯一写者关闭）
    Workers-->>Main: 所有 Worker 消费完/检测到取消后退出，workersWG.Wait() 返回
    Main->>Results: close(results)（全部写者已退出，100% 安全！）
    Agg-->>Main: 读空 results 直至关闭，close(aggDone)
    Main->>Main: 生成 Summary（根据父 ctx.Err() 判断 Interrupted）
```

#### 三个极易被忽略的工程细节（看懂就超越 80% 初学者）：

1. **为什么把 `ctx` 和 `runCtx` 拆成两层？**
   - 当用户运行 `gopulse -d 10s ...` 时，10 秒后 `runCtx` 会因为 `context.WithTimeout` 自动结束——这是**正常跑完**，报告里 `Interrupted` 必须为 `false`。
   - 当用户跑到第 3 秒按下 `Ctrl+C` 时，根 `ctx`（来自 `signal.NotifyContext`）被取消，此时 `ctx.Err() != nil`，报告里 `Interrupted` 为 `true`，并醒目提示这是“已完成部分的阶段报告”。
2. **为什么在 `dispatchJobs` 的 `select` 之前还要多写一行 `if ctx.Err() != nil`？**
   - 在 Go 中，如果 `select` 的两个分支（`<-ctx.Done()` 与 `jobs <- struct{}{}`）**同时就绪**，Go 运行时会**伪随机 50/50 挑一个执行**！
   - 先做一次显式 `if ctx.Err() != nil { return }`，就能确保一旦取消信号到达，Dispatcher 绝对不会再多塞多余任务进缓冲队列。
3. **为什么 Worker 往 `results <- res` 发送时不需要 `select { case <-ctx.Done(): }`？**
   - 这是一个反直觉但非常关键的架构设计：因为 **Aggregator 永不提前退出**，它始终在消费 `results`，直到所有 Worker 全部退出（`workersWG.Wait()`）后主流程才 `close(results)`。
   - 如果 Worker 在发送结果时因为 `ctx.Done()` 丢弃了 `res`，反而会导致已经完成的请求统计丢失，或者 `Acquire` 出来的对象没有被 `Release`！保证下游畅通排空，才能做到 **Ctrl+C 时已完成数据 0 丢失、0 阻塞、0 泄漏**。

---

### 4.2 纯手写并发安全令牌桶限速器（`internal/limiter`）

> **零基础术语扫盲——什么是令牌桶（Token Bucket）？**  
> 想象景区门口有一个最多放 `burst` 张门票的箱子，工作人员按固定速度 `rate`（比如每秒 100 张）往箱子里放票，满了就不再放。游客（请求）来一次拿走 1 张票才能入园；如果箱子空了，游客就得排队等下一张票生成。它既能把长期平均流量稳稳锁死在 `rate`（QPS），又能通过 `burst` 控制允许的瞬时并发突刺。

在 [`internal/limiter/limiter.go`](../internal/limiter/limiter.go) 中，我们**没有**另起一个后台 `time.Ticker` 协程每隔几毫秒往 Channel 里塞令牌（那样不仅多占协程，而且在高 QPS 如 50,000 QPS 下，Windows/Linux 操作系统定时器精度根本做不到每 20 微秒准时唤醒一次！）。

取而代之，GoPulse 采用了与 Go 官方扩展库 `golang.org/x/time/rate` 同源的 **惰性计算 + 预借债务（Debt Reservation）算法**：

```mermaid
flowchart TD
    Req["协程调用 Wait(ctx)"] --> Lock["加锁 l.mu.Lock()"]
    Lock --> Refill["按 now - l.last 计算期间应补充令牌数<br/>并封顶在 burst"]
    Refill --> Deduct["预扣 1 个令牌：l.tokens -= 1.0"]
    Deduct --> Check{"l.tokens >= 0 ?"}
    Check -- "是（有余票）" --> UnlockGo["解锁并立即返回 nil 放行"]
    Check -- "否（欠债 deficit = -tokens）" --> Calc["计算等待时长 = deficit / rate"]
    Calc --> UnlockWait["立刻解锁 l.mu.Unlock()！<br/>绝不持锁 Sleep"]
    UnlockWait --> Timer["创建 time.NewTimer(waitDur)<br/>defer timer.Stop()"]
    Timer --> Select{"select 等待"}
    Select -- "<-timer.C 到点" --> Ok["返回 nil 放行"]
    Select -- "<-ctx.Done() 被取消" --> Refund["加锁退还预借的 1 个令牌<br/>返回 ctx.Err()"]
```

**核心亮点**：
- **极短临界区**：锁内只做几次浮点数加减法（纳秒级），绝对不在持锁期间调用 `time.Sleep`，多核并发下零排队阻塞。
- **拒绝 `time.After` 泄漏**：高频限速循环中若用 `time.After`，每次被 `ctx.Done()` 提前打断都会留下未到期的底层 Timer 堆对象；改用 `time.NewTimer` + `defer timer.Stop()` 彻底杜绝内存毛刺。
- **取消退还机制（`refund`）**：如果协程 A 预借了 1 秒后的令牌，但 10ms 后被取消，如果不把欠债还回去，协程 B 会白白替 A 多等 1 秒！`refund(1.0)` 保证了精准限速。
- **可注入时钟（`newWithClock`）**：单元测试无需依赖不稳定的真实 `time.Sleep`，毫秒内完成确定性边界验证。

---

### 4.3 HTTP 连接池调优与 `resp.Body` 排空铁律（`internal/client`）

> **零基础术语扫盲——什么是 HTTP Keep-Alive 与 `TIME_WAIT`？**  
> 每次建立一条新的 TCP 连接都要经过“三次握手”，关闭连接时主动关闭方会把本地临时端口留在 `TIME_WAIT` 状态长达 **60~120 秒**（防止网络中迟到的旧数据包串线）。如果每秒建连 5,000 次且不复用，几秒内就会把操作系统的 **临时端口池**（Windows 默认仅 16,384 个：49152~65535）全部吃光，报错 `Only one usage of each socket address`（Linux 为 `cannot assign requested address`）！  
> **HTTP Keep-Alive（长连接复用）**允许多个 HTTP 请求排着队复用同一条已建好的 TCP 连接，把几万次建连压缩成几十条长连接。

Go 的 `http.DefaultTransport` 藏着两个让 90% 新手线上翻车的暗坑（详见配套 [ADR-001](./adr/001-transport-and-pool-tuning.md)）：

```mermaid
sequenceDiagram
    participant W as Worker 协程
    participant Pool as http.Transport 空闲池
    participant Srv as 目标 HTTP 服务

    Note over W,Srv: ✅ 正确路径（GoPulse 默认）
    W->>Pool: 申请复用空闲连接
    Pool-->>W: 命中已有 TCP 长连接（0 次握手！）
    W->>Srv: 发送 HTTP 请求
    Srv-->>W: 返回 16KB 响应头 + Body
    W->>W: io.Copy(io.Discard, resp.Body) 读到 EOF
    W->>Pool: resp.Body.Close() → TCP 连接安全归还空闲池！

    Note over W,Srv: ❌ 踩坑路径（--no-drain-body 或 MaxIdleConnsPerHost=2）
    W->>Srv: 未读完 16KB Body 就直接 resp.Body.Close()
    W--xSrv: net/http 判定流边界未知，强制发送 FIN/RST 销毁 TCP 连接！
    Note over W: 下一次请求被迫重新 TCP 三次握手，最终引发 TIME_WAIT 端口耗尽！
```

---

### 4.4 有界内存指标聚合、尾延迟与 `sync.Pool` 所有权契约（`internal/metrics`）

> **零基础术语扫盲——为什么架构师只盯 P95 / P99，不轻信平均延迟（Mean）？**  
> 假设 99 个请求耗时 5ms，1 个请求卡了 5,000ms：
> - **平均延迟（Mean）** = `(99*5 + 5000)/100 ≈ 55ms`，看起来“还不错”；
> - **P99 延迟** = `5,000ms`（代表最慢的那 1% 用户整整等了 5 秒！）。  
> 在微服务调用链里，一个页面请求后端 10 个接口，只要每个接口有 1% 概率慢，页面遇到慢请求的概率就高达 $1 - 0.99^{10} \approx 9.6\%$！所以后端服务等级协议（SLA，Service Level Agreement）永远以 **P95 / P99** 为核心考核指标。

GoPulse 在 [`internal/metrics/metrics.go`](../internal/metrics/metrics.go) 做了三层工程加固：
1. **有界蓄水池采样（Algorithm R Reservoir Sampling）**：
   - 请求量 $\le 200,000$ 时，保存全部延迟并计算 **100% 精确分位数**；
   - 请求量超过 $200,000$ 时，不再无限 `append` 切片（防 OOM），而是按概率 `maxSamples / totalRequests` 替换已有槽位，数学上保证任意样本被保留的概率严格相等，把延迟数组内存永久封顶在约 **1.6 MB**！
2. **`sync.Pool` 严格单向所有权转移**：
   - `Worker` 调用 `pool.Acquire()` 借出对象 → 写入结果 → 发给 `results` 通道（**交出所有权，此后绝不再碰该指针**） → `Aggregator` 读完统计后调用 `pool.Release(res)`（内部先 `Reset()` 清空 `Err` 指针防内存滞留，再 `Put()` 回池）。
3. **语义化错误分类**：
   - 利用 Stage 1 学过的 `errors.Is` / `errors.As` 拆包错误链，精准区分 `timeout`、`canceled`、`dns_error`、`connection_refused`、`ephemeral_port_exhausted`（临时端口耗尽）等根因。

---

### 4.5 健康巡检三态状态机与防告警风暴（`internal/monitor`）

如果目标服务只是偶发抖动失败 1 次就立刻半夜打电话告警，或者宕机期间每隔 2 秒发一条告警刷爆钉钉/飞书群，就会演变成**告警风暴（Alert Fatigue）**。[`internal/monitor/monitor.go`](../internal/monitor/monitor.go) 用显式三态状态机优雅解决：

```mermaid
stateDiagram-v2
    [*] --> HEALTHY
    HEALTHY --> HEALTHY: 探活成功
    HEALTHY --> DEGRADED: 探活失败 (连续失败 < threshold)
    HEALTHY --> ALERTING: 探活失败 (threshold == 1，触发 [ALERT])

    DEGRADED --> HEALTHY: 探活成功（抖动自愈，不误报）
    DEGRADED --> DEGRADED: 继续失败 (< threshold)
    DEGRADED --> ALERTING: 连续失败 == threshold<br/>触发 1 次 [ALERT]！

    ALERTING --> ALERTING: 持续失败（保持状态，不再重复轰炸告警）
    ALERTING --> HEALTHY: 探活成功<br/>触发 1 次 [RECOVERED] 恢复通知！
```

---

## 5. 高发踩坑与反模式（红黑榜）

### 坑 1：在多个并发 Worker 中复用同一个 `bytes.Reader` 作为 POST Body
- **❌ 错误写法**：
  ```go
  // 在循环外创建一次 Reader，传给 50 个 Worker 共用
  bodyReader := bytes.NewReader(spec.Body)
  req, _ := http.NewRequestWithContext(ctx, "POST", url, bodyReader)
  ```
  **后果**：`bytes.Reader` 内部维护了可变的读取游标 `i int64`，多协程并发读取直接触发 **Data Race**，且第一个 Worker 读完后后续 49 个 Worker 发出去的全是空 Body！
- **✅ 正确写法**（见 [`internal/client/client.go`](../internal/client/client.go)）：
  ```go
  // spec.Body 是只读 []byte；每次请求构造一个极轻量的独立 bytes.NewReader 包装器
  if len(spec.Body) > 0 {
      bodyReader = bytes.NewReader(spec.Body)
  }
  ```

### 坑 2：直接 `import _ "net/http/pprof"` 挂到全局 `DefaultServeMux`
- **❌ 错误写法**：
  ```go
  import _ "net/http/pprof"
  go http.ListenAndServe(":6060", nil) // 监听 0.0.0.0:6060，局域网/公网人人可抓你的堆内存！
  ```
- **✅ 正确写法**（见 [`cmd/gopulse/main.go`](../cmd/gopulse/main.go) `startPprofServer`）：
  显式创建独立 `http.NewServeMux()`，手动注册 `pprof.Index/Profile/Trace` 路由，并默认严格绑定到回环地址 `127.0.0.1:6060`，退出时调用 `srv.Shutdown()` 零泄漏回收。

### 坑 3：在 `sync.Pool` 中忘记 `Reset()` 或提前 `Release()`
- **❌ 错误写法**：
  ```go
  pool.Release(res)
  log.Println(res.StatusCode) // 致命 Use-After-Put！另一协程可能已把 res 领走并改写！
  ```
- **✅ 正确写法**：严格遵守“谁最后消费，谁负责 `Reset()` + `Release()`”，且 `Release` 之后立刻脱离该指针作用域。

---

## 6. AI 生成代码审查哨兵（让 AI 写 Go 压测工具必查 5 行）

如果你让 AI 帮你从零写一个 Go HTTP 压测 CLI，请用这 5 条雷达逐行扫雷：

1. **查 `http.Client` 初始化位置**：AI 经常在每个 Worker 协程内部 `client := &http.Client{}`，导致 N 个协程各自维护独立连接池甚至永不复用！必须全局只建一个 `*http.Client` 并显式配大 `MaxIdleConnsPerHost`。
2. **查 `resp.Body` 关闭前有没有 `io.Copy(io.Discard, resp.Body)`**：AI 90% 的概率只写 `defer resp.Body.Close()`，小响应体测不出问题，一旦压测真实大 JSON 接口，连接复用瞬间失效。
3. **查限速器实现**：AI 常常写出“在 `mu.Lock()` 里直接 `time.Sleep()`”或在循环里写 `<-time.After(...)`，前者锁死并发吞吐，后者高频泄露 Timer 对象。
4. **查 `Ctrl+C` 关闭顺序**：AI 经常在收到信号后直接粗暴 `close(results)`，导致在途 Worker 写入结果时直接 `panic: send on closed channel` 崩溃，丢掉全部阶段报告。
5. **查延迟切片内存上限**：AI 习惯 `latencies = append(latencies, d)` 无限追加，跑一个小时 5000 万次压测直接吃掉 400MB+ 内存并在排序时卡死。

---

## 7. 思考题与架构扩展挑战（Check Your Understanding）

1. **源码原理题**：在 [`internal/engine/engine.go`](../internal/engine/engine.go) 中，`results` 通道的缓冲容量设为了 `cfg.Concurrency * 2`。如果把它改成无缓冲通道 `make(chan *metrics.Result)`，优雅停机还会保持无死锁吗？吞吐性能上会有什么影响？
2. **系统排障题**：为什么在 Windows 上把 `--disable-keepalive` 打开后连跑 2 万次本地压测，会出现大量 `ephemeral_port_exhausted`（`Only one usage of each socket address`）错误，而开启 Keep-Alive 后跑 10 万次却 0 错误？
3. **架构演进思考题**：如果未来需要用 GoPulse 压测分布式集群，单台压测机自身网卡或 CPU 成了瓶颈（需要 50 万 QPS），你会如何把当前的单机 `Runner` 演进为“Master + 多节点 Agent”分布式压测架构？聚合延迟分位数时还能直接把所有原始延迟发回 Master 排序吗？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **关于 `results` 缓冲容量**：
   - **正确性**：改成无缓冲通道依然**不会死锁**，因为 Aggregator 始终持续消费直到所有 Worker 退出后才关闭 `results`。
   - **性能**：改成无缓冲后，每次 Worker 完成请求都必须和单一 Aggregator 协程同步握手等待，遇到 Aggregator 正在短暂加锁或切换时，会直接阻塞 Worker 发起下一次 HTTP 请求（产生微阻塞抖动）。给 `2 * Concurrency` 缓冲相当于吸收瞬时批处理波峰，让 Worker 写完立刻继续发下一个请求。
2. **关于 Windows 临时端口耗尽**：
   - 关闭 Keep-Alive 后，客户端每次请求结束主动关闭 TCP 连接，该四元组 `(127.0.0.1, ephemeral_port, 127.0.0.1, 18080)` 会进入操作系统的 `TIME_WAIT` 状态长达 60~120 秒不可复用。Windows 默认动态端口仅约 16,384 个（49152~65535），短时间超过 1.6 万次短连接就会瞬间枯竭。
   - 开启 Keep-Alive 且 `MaxIdleConnsPerHost >= Concurrency` 后，50 个 Worker 全程只占用 ~50 个固定本地端口，10 万次请求复用这 50 条连接，完全不产生 `TIME_WAIT` 堆积！
3. **关于分布式压测演进与分位数合并**：
   - **架构**：拆分为 Control Plane（Master 下发任务配置、汇总报表）与 Data Plane（多台无状态 Agent 各自运行 GoPulse `engine.Runner`）。
   - **关键坑点**：**P99 不能直接求多台机器 P99 的平均值**（数学上严重失真！）。也不能把亿级原始耗时全传回 Master（打爆内网带宽）。工业界标准解法是采用**可合并的概率直方图数据结构**（如 **HDR Histogram** 或 **t-digest**）：每台 Agent 本地用几 KB 内存维护一份直方图，结束时只把几 KB 压缩结构上报 Master，由 Master 无损合并后再统一算出全局精准 P99！

</details>
