# ADR-001：`http.Transport` 连接池调优、响应体排空与 `sync.Pool` 对象复用权衡

- **状态**：已采纳（Accepted）
- **所属项目**：`01-gopulse`
- **关联阶段**：`Stage 1`

---

## 1. 背景与约束（Context）

`GoPulse` 是纯 Go 标准库实现的高并发 HTTP 压测与站点健康巡检引擎，既作为 Stage 1 并发与调优内功的结业项目，也将在 Stage 2–3 直接用于压测项目二 `FlashFlow`（并发度通常在 `50 ~ 500` workers，吞吐数千至数万 RPS）。

作为**压测发包机**，一个致命的工程约束是：**压测工具本身绝对不能先于被测服务成为瓶颈**。如果在高并发压测中出现以下两种问题，测出来的 P99 延迟和错误率就会彻底失真：
1. **网络层瓶颈**：频繁重建 TCP 连接导致 CPU 消耗在三次握手与内核 Socket 分配上，甚至触发宿主机（尤其是 Windows 16,384 个默认临时端口）的 `TIME_WAIT` 端口枯竭。
2. **内存与 GC 瓶颈**：在数万 RPS 的热路径上每秒创建数万个短生命周期结果结构体指针，引发高频堆分配和 GC 扫描压力（Mark Assist）。

因此，我们需要在**HTTP 客户端连接池策略**和**压测结果对象复用策略**两个关键点上做出明确的架构权衡。

---

## 2. 备选方案对比（Options Considered）

### 决策维度 A：`http.Transport` 连接池与 `resp.Body` 处理策略

| 维度 | 方案 A1：调优 Transport 连接池 + 强制排空 `resp.Body`（推荐） | 方案 A2：直接使用 `http.DefaultClient` / 默认 Transport | 方案 A3：关闭 Keep-Alive（短连接模式）或忘记排空 `resp.Body` |
| :--- | :--- | :--- | :--- |
| **核心思路** | 全局复用单一 `*http.Client`；将 `MaxIdleConnsPerHost` 设为 `max(concurrency, 100)`；每次请求结束前执行 `io.Copy(io.Discard, resp.Body)` 再 `Close()` | 直接使用 Go 标准库默认 `MaxIdleConnsPerHost = 2` | 每次请求关闭连接，或仅调 `resp.Body.Close()` 不读取未消费字节 |
| **优势** | TCP 连接稳定复用（接近并发数 `C` 条连接），零握手抖动、低 CPU、不耗尽临时端口 | 代码少写 10 行，低并发（<=2）场景表现正常 | 可用于刻意模拟“海量独立新用户建连”的极端网关压测场景 |
| **劣势与风险** | 需要显式在程序退出时调用 `CloseIdleConnections()` 清理空闲读协程；需要开发者牢记排空 Body | 一旦压测单一目标并发度 > 2（如 `-c 50`），其余 48 条连接用完即毁，疯狂触发新建连接与 `TIME_WAIT` | 吞吐暴跌 2~5 倍，高并发下几秒内触发 Windows/Linux 临时端口枯竭（`ephemeral_port_exhausted`） |
| **复杂度 / 维护成本** | 低（封装在 `internal/client` 内统一收口） | 极低 | 低（但线上故障排查成本极高） |

> **深度揭秘（直击 Go 标准库源码真相）：为什么“不排空 `resp.Body`”在写小 Demo 时经常测不出来？**  
> 1. 在 **Go 1.23–1.24** 中，`net/http` 只要遇到未读到 EOF 就提前 `Close()` 的非空 Body，就会在 `persistConn.readLoop` 判定连接不可复用并直接关闭 TCP 连接（仅极小响应偶发已被读入 4KB `bufio.Reader` 缓冲区）。  
> 2. 在 **更新版本 Go（如本机实测 Go 1.27，详见 `net/http/transport.go`）**中，标准库新增了 `maybeDrainBody` 后台兜底机制，上限为 **`maxPostCloseReadBytes = 256 << 10`（256 KB）** 与 `maxPostCloseReadTime = 50ms`：  
>    - 若未读响应体 $\le 256\text{ KB}$，标准库会**额外派生一个后台协程**尝试异步补排空（仍会引入多余协程调度、额外内存分配与竞态建连，且压测工具测出的延迟会因为没读 Body 而严重失真）；  
>    - 一旦响应体 **$> 256\text{ KB}$**（如真实商品列表/报表 JSON，见下方 `300KB` 基准）或慢网络排空超时 50ms，标准库直接放弃排空并 **100% 强制销毁底层 TCP 连接**！  
> 3. **结论**：无论使用哪个 Go 版本，生产代码和压测客户端都必须**显式排空 `resp.Body` 到 EOF 再 `Close()`**，才能同时保证连接 100% 复用、零多余后台协程与端到端延迟测量准确。

### 决策维度 B：高并发 `Result` 对象传递与内存分配策略

| 维度 | 方案 B1：`*metrics.Result` + `sync.Pool` 复用（采纳，并保留 `--no-pool` 对比开关） | 方案 B2：每次 `new(metrics.Result)` 走普通堆分配 | 方案 B3：Channel 直接传值 `chan metrics.Result`（值拷贝） |
| :--- | :--- | :--- | :--- |
| **核心思路** | Worker 从 `ResultPool.Acquire()` 借出指针 → 发送到 `results` 通道 → Aggregator 统计完后 `Reset()` 并 `Release()` 回池 | 每次请求分配一个 64 字节堆对象，交由 GC 回收 | Channel 内部缓冲区直接存放结构体值（64B/槽），不走堆指针分配 |
| **优势** | 稳态下热路径达到 **`0 B/op, 0 allocs/op`**；在教学上直观展示 `sync.Pool` 的所有权转移、`Reset()` 防脏数据与 Benchmark 量化对比 | 实现最简单，绝对没有 Use-After-Put 风险 | 同样接近零堆分配，且没有 `sync.Pool` 悬垂引用风险（注意 `Err` 接口字段若非空仍指向堆） |
| **劣势与风险** | 若忘记 `Reset()` 会串数据，若 `Release` 后误用指针会触发数据竞态；GC 周期会自动清空池中闲置对象 | 在高 QPS（如 50k RPS）下每秒额外产生 50,000 次 64B 堆分配，增加 GC 标记工作量 | 当 `Result` 结构体未来扩展更多字段（如分阶段耗时 DNS/TLS/TTFB）变得较大时，Channel 拷贝开销线性上升 |
| **复杂度 / 维护成本** | 中（通过 `ResultPool` 封装和单向所有权契约把风险锁死在 `engine` 内部） | 低 | 低 |

---

## 3. 最终决策（Decision）

我们决定采纳 **方案 A1 + 方案 B1**，具体落点如下：

1. **连接池生产默认值 + 实验劣化开关共存**：
   - 在 [`internal/client/client.go`](../../internal/client/client.go) 中，`DefaultConfig(concurrency)` 自动设置 `MaxIdleConnsPerHost = max(concurrency, 100)`、`MaxIdleConns = maxIdlePerHost * 2`、`DrainBody = true`。
   - 同时保留 `--disable-keepalive`、`--max-idle-per-host`、`--no-drain-body` 三个实验开关，让学员无需改一行代码就能在本地亲手复现连接池未调优带来的性能断崖。
2. **严格所有权封装的 `ResultPool`**：
   - 在 [`internal/metrics/metrics.go`](../../internal/metrics/metrics.go) 封装 `ResultPool`（支持 `--no-pool` 对比），强制在 `Acquire()` 和 `Release()` 两端调用 `Reset()` 清空所有字段（含 `Err` 接口指针），并在 `engine.Runner` 中严格保证“Worker 发完即脱手，Aggregator 消费完即归还”的单向所有权流。

### 实测量化验证依据（Windows 11 / Go 1.23+ / 13th Gen i9-13980HX）

**1）`ResultPool` 内存分配对比**（命令：`go test -bench=BenchmarkResultPool -benchmem -benchtime=500ms ./internal/metrics`）：

| 方案 | 单次耗时 (`ns/op`) | 堆内存分配 (`B/op`) | 分配次数 (`allocs/op`) |
| :--- | :---: | :---: | :---: |
| **`ResultPool` 开启（`sync.Pool`）** | **0.57 ns/op** | **0 B/op** | **0 allocs/op** |
| **`ResultPool` 关闭（每次堆分配）** | 18.50 ns/op | 64 B/op | 1 allocs/op |

**2）`http.Transport` 连接池与 Body 排空对比**（本机实测命令：`go test -run=^$ -bench=BenchmarkClient -benchmem -benchtime=300x ./internal/client`）：

| 基准项 | 单次耗时 (`ns/op`) | 300 次请求新建 TCP 连接数 (`tcp_conns`) | 堆分配 (`B/op`) | 分配次数 (`allocs/op`) | 核心结论 |
| :--- | :---: | :---: | :---: | :---: | :--- |
| **`KeepAliveTuned`（16KB，生产默认）** | **54,761 ns/op** | **40**（全程复用） | **17,566 B/op** | **105** | 基准最优，10 万+ 请求稳定 0 端口错误 |
| **`DefaultMaxIdle2`（16KB，默认坑）** | 70,623 ns/op (+29%) | **109**（2.7x 重建） | 21,852 B/op | 121 | 持续高压下连接反复淘汰、堆积 `TIME_WAIT` |
| **`NoKeepAlive`（16KB，禁长连接）** | 139,493 ns/op (+155%) | **300**（100% 重建） | 36,838 B/op | 173 | Windows 下短时过 1.5 万次即触发 `ephemeral_port_exhausted` |
| **`DrainBody_300KB`（300KB，显式排空）** | **70,843 ns/op** | **35**（全程复用） | **17,276 B/op** | **103** | 大响应体依然零重建、低内存分配 |
| **`NoDrainBody_300KB`（300KB，不排空）** | 152,185 ns/op (+115%) | **300**（100% 重建） | 36,255 B/op | 179 | 越过 256KB 兜底阈值后连接池彻底崩盘！ |

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - 高并发本地/内网压测下，TCP 连接数严格收敛在并发度附近，彻底消除 `TIME_WAIT` 端口耗尽问题，让后续压测 `FlashFlow` 得到的 RPS 与 P99 数据真实可信。
  - 学员既掌握了 `http.Transport` 调优与 `sync.Pool` 实战技巧，也通过量化 Benchmark 看清了每一项优化的真实边界。
- **接受的代价与缓解措施**：
  - **代价 1（`sync.Pool` 误用风险）**：如果未来维护者不小心把 `*metrics.Result` 缓存到外部切片里又调用了 `Release`，会出现极难排查的数据串台。**缓解**：所有权流转仅局限在 `internal/engine/engine.go` 的 20 行闭环内，并且所有测试强制通过 `go test -race ./...` 门禁。
  - **代价 2（小场景过度优化警示）**：在真实业务代码里，如果每秒只有几百 QPS，或者传递的是小型纯值结构体（无大字节缓冲），**不要盲目滥用 `sync.Pool`**——直接传值或走堆分配往往更安全、可读性更高。只有经过 `pprof` 证实内存分配成为热点后才应引入对象池。
- **何时推翻本决策（架构演进红线）**：
  1. **压测超大流式响应（如大文件下载或 GB 级流）**：`io.Copy(io.Discard, resp.Body)` 会消耗大量客户端网卡带宽，此时应改为 `io.CopyN(io.Discard, resp.Body, maxDrainBytes)` 限制最大排空字节数，超限则主动断连。
  2. **需要支持 HTTP/2 多路复用极高并发或 HTTP/3（QUIC）**：当压测目标全面切到 HTTP/2 且单连接多路复用成为瓶颈时，需引入多连接分片 Transport 或支持自定义 `MaxConnsPerHost` 与 TLS Session 复用策略。
  3. **单机压测突破 10 万+ RPS 极值**：此时 `net/http` 标准库每请求的 `http.Request`/`Header` 堆分配（约 90 allocs/op）会成为主要开销，可评估切向零分配 HTTP 客户端实现（如 `fasthttp`）或演进为多节点分布式压测集群。
