# 00 — 全阶段架构术语速查表 & 可直接喂给 AI 的红线约束手册

> **定位**：本手册是贯穿 `golangExpert` 全课程的**架构师随身速查卡**与 **AI 编程护栏库**，随每个阶段收官增量沉淀：
> - ✅ **Stage 0–1（已收录）**：Go 语言内核、内存模型、并发调度、生命周期、测试、GC 与 `pprof` 调优
> - ✅ **Stage 2（已收录）**：`net/http`/Gin、Clean Architecture、PostgreSQL MVCC/行锁/百万级大表索引、Redis 缓存与安全鉴权
> - ⏳ **Stage 3（将于 `M2-T6` 追加）**：Redpanda/Kafka 消息队列、分布式一致性/Outbox、gRPC、高可用容错与 OpenTelemetry 可观测性
> - ⏳ **Stage 4（将于 `M3-T2b` 追加）**：GORM vs `sqlc`、LLM Gateway 流控背压、RAG/`pgvector`、Agent 状态机与容量估算
> - ⏳ **全阶段定稿（将于 `M3-T5a` 汇总校验）**

---

## 第一部分：Stage 0–1 核心术语与边界口诀速查表

### 1.1 语法基石、内存模型与核心容器

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **零值（Zero Value）** | 声明变量不赋初值时的确定默认值（`0`/`""`/`false`/`nil`） | 告别 JS `undefined` 与 Python `NameError` | 让结构体零值直接可用（如 `sync.Mutex`、`bytes.Buffer`）[00a](../01-go-internals/00a-syntax-basics-types-and-control-flow.md) |
| **`defer` 延迟调用** | 注册在当前函数返回前按**后进先出（LIFO）**执行的清理动作 | 类似 JS `try-finally` / Python `with` | 参数在**注册时立即求值**；严禁在 `for` 大循环里裸写 `defer` [00b](../01-go-internals/00b-functions-closures-defer-and-structs.md) |
| **值语义与指针（Value Semantics & Pointer）** | Go 一切赋值与传参都是**值拷贝**；`*T` 是 8 字节内存地址纸条 | JS 对象隐式传引用 vs Go 显式区分实体砖头与门牌号 | 小且不可变传值，大/含锁/需修改传指针；同类型接收者保持一致 [01](../01-go-internals/01-memory-values-pointers.md) |
| **结构体内存对齐（Memory Alignment）** | CPU 按字长边界读取内存，字段排布不当会插入填充字节（Padding） | 前端/Python 无法直接干预对象内存排布 | 高频大数组结构体按字段体积**从大到小排列**省内存 [01](../01-go-internals/01-memory-values-pointers.md) |
| **切片三元组（Slice Header：`ptr/len/cap`）** | 24 字节轻量视图头，指向一块可被多个切片共享的底层数组 | JS `Array.slice()` 深拷贝新数组 vs Go `s[a:b]` 零拷贝共享窗口 | 子切片防污染用 `s[a:b:b]` / `slices.Clone`；`append` 必接返回值 [02a](../01-go-internals/02a-slice-internals.md) |
| **`nil` 切片 vs 空切片** | `var s []int`（`Data=nil`）与 `make([]int, 0)`（非 `nil` 空数组） | JS/Python 中 `[]` 永远编码为 `[]` | 对外 JSON API 列表字段初始化为空切片，防前端收到 `null` 崩溃 [02a](../01-go-internals/02a-slice-internals.md) |
| **Map 并发写 Fatal** | Go 原生 `map` 为追求速度不加锁，多协程并发读写直接崩溃进程 | Python 有 GIL、JS 单线程几乎不遇此问题 | `fatal error` 连 `recover()` 都救不了！并发必须加锁或 `sync.Map` [02b](../01-go-internals/02b-map-string-utf8-internals.md) |
| **UTF-8 / `byte` / `rune`** | Go `string` 是不可变 UTF-8 字节序列，`byte` 是 1 字节，`rune` 是 1 个 Unicode 码点 | JS `str.length` 算 UTF-16 码元；Go `len(s)` 算字节数 | 算字符数用 `utf8.RuneCountInString`；循环拼接字符串必用 `strings.Builder` [02b](../01-go-internals/02b-map-string-utf8-internals.md) |

### 1.2 组合、接口、泛型与错误处理

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **结构体嵌入（Struct Embedding）** | 匿名嵌入其他结构体，自动提升其字段与方法，实现代码复用 | 替代传统 `class extends` 继承 | 组合不是继承！无父类动态多态，保持扁平结构 [03a](../01-go-internals/03a-composition-and-interfaces.md) |
| **隐式接口（Implicit Interface）** | 无需 `implements`，只要实现方法集就自动满足该接口 | 类似 TS 结构化类型 / Python `Protocol`，但运行期真实存在 | **消费方定义极小接口（1~3 方法）**，实现真正依赖反转与易 Mock [03a](../01-go-internals/03a-composition-and-interfaces.md) |
| **`iface`/`eface` 与 `nil` 接口陷阱** | 接口底层是 `(type, data)` 二元组，**仅当两者全为 `nil` 时接口才 `== nil`** | JS/Python 中不存在“带类型的 `nil`”概念 | 函数返回 `error` 时，无错永远显式 `return nil`，绝不返回类型化 `nil` 指针 [03a](../01-go-internals/03a-composition-and-interfaces.md) |
| **类型约束与 `~T`（Generics）** | Go 1.18+ 用接口定义泛型类型集合，`~int` 匹配底层为 `int` 的自定义类型 | TS 泛型编译期擦除 vs Go 务实运行时保留类型 | 通用容器/算法用泛型，业务解耦用接口；拒绝 TS 式类型体操 [03b](../01-go-internals/03b-generics-and-practical-patterns.md) |
| **错误即值与包装链（`%w` / `Is` / `As`）** | `error` 是普通返回值，用 `fmt.Errorf("...: %w", err)` 保留根因链 | 类似 JS `Error({cause})` / Python `raise from` | 判根因用 `errors.Is`，提结构用 `errors.As`；遵循**只处理一次**原则 [04](../01-go-internals/04-error-handling-philosophy.md) |
| **`panic` / `recover` 红线** | 不可恢复的严重异常触发调用栈展开；`recover()` 仅在 `defer` 内直接调用才生效 | 绝不是 JS/Python 的业务 `try-catch`！ | 严禁用 `panic` 做业务报错；仅在顶层入口/子协程做 `recover` 兜底 [04](../01-go-internals/04-error-handling-philosophy.md) |

### 1.3 并发编程、共享内存与生命周期

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Goroutine & GMP 调度器** | 初始仅 **2KB** 栈的用户态协程（G），经逻辑处理器（P）与本地队列多核映射到 OS 线程（M） | 突破 JS 单线程 Event Loop 与 Python GIL，无需 `async/await` 染色 | 子协程 `panic` 会直接炸死整进程；绝不无上限开 `go func()` [05](../01-go-internals/05-goroutine-and-gmp-scheduler.md) |
| **工作窃取（Work Stealing）** | 空闲的 P 主动从全局队列或其他忙碌 P 的本地队列偷一半 G 来执行 | 餐厅闲着的大厨主动去忙翻天的大厨台面上分担订单 | 支撑高并发多核负载均衡的核心机制 [05](../01-go-internals/05-goroutine-and-gmp-scheduler.md) |
| **无缓冲 vs 有缓冲 Channel** | 无缓冲是收发必须同时到场的**同步握手**；有缓冲是固定容量的**有界队列** | 类似 Python `asyncio.Queue` / 工厂传送带 | 牢记**谁写谁关**；绝不在接收方关闭通道；重复关闭必 `panic` [06a](../01-go-internals/06a-channel-basics-and-select.md) |
| **`select` 多路复用** | 同时等待多个 Channel 操作，随机挑选就绪分支，配合 `default` 非阻塞 | 超级加强版 `Promise.race` | 循环内定时别用 `time.After`（易累积定时器），用 `time.NewTimer` [06a](../01-go-internals/06a-channel-basics-and-select.md) |
| **背压（Backpressure）** | 当下游消费不过来时，通过有界队列阻塞或快速拒绝把压力反传给上游 | 奶茶店柜台只设 20 个接单槽，防止接单过多爆仓 OOM | **生产严禁无界队列！** 批处理用阻塞反压，在线 API 用 `429` 快速失败 [06b](../01-go-internals/06b-concurrency-patterns-and-worker-pool.md) |
| **Worker Pool / Pipeline / Fan-out & Fan-in** | 固定并发池限流、多阶段流式流水线、瓶颈阶段横向扇出再扇入汇总 | 替代失控的 `Promise.all(50000)` | 所有并发模式必须在发送和接收两端同时监听退出信号防泄漏 [06b](../01-go-internals/06b-concurrency-patterns-and-worker-pool.md) |
| **数据竞态（Data Race）与 `-race`** | 多个协程无同步并发访问同一内存且至少一方是写操作，导致数据撕裂 | 单线程 JS 几乎不遇，多核 Go 极高发隐蔽杀手 | `count++` 不是原子的！CI 必须强制门禁 `go test -race ./...` [07](../01-go-internals/07-sync-primitives-and-memory-model.md) |
| **`sync` 全家桶与 `errgroup`** | `Mutex`/`RWMutex` 互斥锁、`WaitGroup` 等待组、`Once` 单次、`Pool` 复用、`atomic` 原子、`errgroup` 协作错误与取消 | 补齐多核共享状态并发安全原语 | 默认用 `Mutex`；含写操作（如 LRU `Get`）绝不能用 `RLock`；严禁值拷贝锁 [07](../01-go-internals/07-sync-primitives-and-memory-model.md) |
| **`context.Context` 树形取消** | 贯穿整条调用链的不可变父子生命树，实现单向级联取消、超时取紧与只读元数据透传 | 服务端全链路超级加强版 `AbortController` | `ctx` 永远放**第一个参数**、绝不塞进 Struct、`WithCancel/Timeout` 必配 `defer cancel()` [08](../01-go-internals/08-context-propagation-and-lifecycle.md) |
| **Goroutine 泄漏（Goroutine Leak）** | 协程因永久阻塞在无人收发的 Channel 或死等 IO 而永不退出，持续吞噬内存直至 OOM | 比前端忘记 `removeEventListener` 严重十倍的服务端慢性毒药 | 写下 `go func()` 前先问：**“它什么时候、靠什么信号一定会退出？”** [08](../01-go-internals/08-context-propagation-and-lifecycle.md) |

### 1.4 测试工程化、运行时内核与性能调优

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **表格驱动测试（Table-Driven Tests）** | 用用例结构体切片 + `for` + `t.Run()` 统一驱动多组边界测试 | 对应 Jest `test.each` / Pytest `parametrize` | 封装断言必加 `t.Helper()`；清理并行资源用 `t.Cleanup()` 不用 `defer` [09](../01-go-internals/09-testing-benchmark-fuzzing.md) |
| **`httptest`（Recorder vs Server）** | `NewRecorder` 纯内存直调 Handler；`NewServer` 起随机端口真实本地 HTTP 服务 | 替代 `supertest` 且无需硬编码端口 | 测自家 Handler 用 `NewRecorder`，测 HTTP Client 链路用 `NewServer` [09](../01-go-internals/09-testing-benchmark-fuzzing.md) |
| **Benchmark 指标（`ns/op` / `B/op` / `allocs/op`）** | 单次操作耗时（纳秒）、堆分配字节数、堆分配次数 | 类似 `tinybench`，但自带精确堆分配统计 | 必写 `b.ReportAllocs()`、`b.ResetTimer()` 与包级 `sink` 防编译器消除 [09](../01-go-internals/09-testing-benchmark-fuzzing.md) |
| **模糊测试（Coverage-Guided Fuzzing）** | 由代码覆盖率引导自动变异海量畸形输入，专抓边界 `panic` 与不变量漏洞 | 对应 `fast-check` / `hypothesis`，Go 原生内置 | 凡解析外部不可信输入的模块，必补 `FuzzXxx` 并将失败语料入库回归 [09](../01-go-internals/09-testing-benchmark-fuzzing.md) |
| **逃逸分析（Escape Analysis）** | 编译器在编译期决定变量留**栈（零 GC）**还是移到**堆（需 GC）** | JS/Python 几乎全放堆；Go 优先放栈 | 别靠过时博客瞎猜，永远用 `go build -gcflags="-m"` 看编译器真相 [10a](../01-go-internals/10a-escape-analysis-and-gc.md) |
| **三色标记 GC / 混合写屏障 / Mark Assist** | 并发将对象涂白/灰/黑回收垃圾；写屏障防并发误杀活对象；分配过快触发业务协程协助扫描 | 对比 V8 分代 GC；Go 追求亚毫秒级 STW | 治本之道是降低 `allocs/op` 与大缓存里的指针数；严禁业务手动调 `runtime.GC()` [10a](../01-go-internals/10a-escape-analysis-and-gc.md) |
| **`GOGC` 与 `GOMEMLIMIT`** | `GOGC` 按存活堆增长比例触发 GC；`GOMEMLIMIT` 为容器设定软内存上限红线 | 类似 Node `--max-old-space-size`，但会智能提前 GC 保命 | 容器部署必配 `GOMEMLIMIT`（留 10%~15% 余量）彻底杜绝 OOMKill [10a](../01-go-internals/10a-escape-analysis-and-gc.md) |
| **`pprof`（`flat`/`cum` & `inuse`/`alloc`）** | 内置低开销采样剖析器，支持 CPU、Heap、Goroutine、Mutex、Block 维度 | 服务端版 Chrome DevTools Profiler，可线上安全直采 | **严禁挂公网业务端口！** 查内存泄漏看 `-inuse_space`，查 GC 压力看 `-alloc_space` [10b](../01-go-internals/10b-pprof-and-trace-troubleshooting.md) |
| **`go tool trace`** | 微秒级并发执行录像机，按时间轴展示每个 P、G、系统调用、锁阻塞与 GC 事件 | 弥补 `pprof` 缺少时间轴的盲区 | CPU 低但 P99 毛刺/并发不饱和时必用；线上抓包控制在 **1~5 秒** [10b](../01-go-internals/10b-pprof-and-trace-troubleshooting.md) |
| **HTTP 连接池与 `resp.Body` 排空** | 全局复用 `*http.Client`，调大 `MaxIdleConnsPerHost` 并读完 `resp.Body` 到 EOF 以复用 TCP 长连接 | 浏览器/前端自动管理池 vs Go 默认单主机仅留 **2** 条空闲连接 | 必调大 `MaxIdleConnsPerHost` 并显式 `io.Copy(io.Discard, resp.Body)` 再 `Close()`，防 `TIME_WAIT` 端口枯竭 [GoPulse ADR-001](../../projects/01-gopulse/docs/adr/001-transport-and-pool-tuning.md) |
| **令牌桶限速器（Token Bucket）** | 按固定速率 `rate` 往容量 `burst` 的桶补充令牌，用“惰性计算 + 锁外 Timer 等待”实现精确 QPS 控制 | 比手写 `setTimeout` 更稳健的并发匀速闸门 | 严禁持锁 `time.Sleep` 或在循环中用 `time.After`；取消等待时须退还预借令牌 [GoPulse 架构](../../projects/01-gopulse/docs/architecture.md) |
| **尾延迟（P95/P99）与蓄水池采样** | P99 代表最慢 1% 请求的延迟门槛；蓄水池采样用固定内存上限等概率保留长时压测样本 | 平均值（Mean）会掩盖极端卡顿 | 后端 SLA 必看 P95/P99；长时压测严禁无界追加原始延迟切片防 OOM [GoPulse 架构](../../projects/01-gopulse/docs/architecture.md) |

---

## 第二部分：可直接复制给 AI 的 Go 工程红线约束清单（Stage 0–1 版）

> **使用方式**：在让 AI（Antigravity / Cursor / Claude / ChatGPT）编写或重构任何 Go 代码前，直接复制下方约束块粘贴到你的项目规则文件或对话指令中，即可提前拦截 **90% 以上** AI 生成 Go 代码的典型生产级隐患！

```markdown
### Go 工程与并发安全红线（Stage 0–1 强制约束）

请严格遵守以下 Go 1.23+ 工程规范，任何违反红线的实现都将被视为不合格代码：

1. **内存与容器安全**
   - 严禁依赖子切片隔离修改：需要截断并防止 `append` 污染原底层数组时，必须使用全切片表达式 `s[a:b:b]`、`copy` 或 `slices.Clone`。
   - 对外 JSON API 的切片字段不得返回 `nil` 切片（会序列化为 `null`），应初始化为空切片 `make([]T, 0)`。
   - 严禁多协程并发读写原生 `map`；已知大致元素数量的热路径切片/Map 必须预分配容量 `make(..., 0, cap)`。
   - 字符串循环拼接严禁使用 `+=`，必须使用 `strings.Builder`（必要时调用 `Grow`）；热循环中禁止调用 `regexp.MustCompile`（必须包级预编译）和不必要的 `fmt.Sprintf`。
   - 小结构体（不可变值对象）优先返回值，不要盲目返回指针诱发堆逃逸；严禁在业务代码中手动调用 `runtime.GC()`。

2. **接口与错误处理**
   - 遵循“消费方定义小接口（1~3 个方法）”原则，使用编译期检查 `var _ Interface = (*Impl)(nil)`。
   - 函数返回 `error` 时，无错误必须显式 `return nil`，严禁返回“带具体类型的 `nil` 指针”导致 `err != nil` 陷阱。
   - 跨层包装错误必须使用 `fmt.Errorf("context: %w", err)`，判断错误统一使用 `errors.Is` / `errors.As`，遵循“只处理一次（不重复打日志又上抛）”。
   - 严禁用 `panic` 处理普通业务错误；`recover()` 仅允许用于顶层入口或独立子协程兜底，且必须直接写在 `defer` 函数体内。

3. **并发、锁与零泄漏铁律**
   - 严禁无上限地为每个任务 `go func()`；批量并发必须通过 Worker Pool、带容量限制的信号量或 `errgroup.SetLimit(N)` 施加显式背压。
   - 写下每一个 `go func()` 前必须明确退出路径，确保上游 `ctx.Done()` 取消或超时后所有子协程 100% 撤退（超时场景下发结果通道必须有缓冲或配合 `select { case ch <- v: case <-ctx.Done(): }`）。
   - `context.Context` 必须作为函数第一个参数显式传递，绝不存入结构体字段；所有 `context.WithCancel` / `WithTimeout` / `WithDeadline` 必须紧跟 `defer cancel()`；`WithValue` 仅限请求级元数据且必须使用未导出自定义 Key 类型。
   - `sync.Mutex` / `RWMutex` / `WaitGroup` 严禁值拷贝；凡临界区内修改任何字段/计数器/链表指针，严禁使用 `RWMutex.RLock()`；循环内定时严禁使用 `time.After`（请用 `time.NewTimer` + `defer timer.Stop()`）。
   - Channel 遵循“谁写谁关”原则，绝不在接收方关闭通道。

4. **测试、性能与可观测安全**
   - 核心逻辑必须提供表格驱动单元测试；封装测试辅助函数第一行必须写 `t.Helper()`；并行测试清理资源使用 `t.Cleanup()` 而非父测试 `defer`，严禁在并行测试中修改全局状态或使用 `t.Setenv()`。
   - HTTP 单元测试使用 `httptest.NewRecorder()` / `httptest.NewServer()`，严禁硬编码端口，严禁使用 `time.Sleep` 赌异步测试时序。
   - Benchmark 必须包含 `b.ReportAllocs()`、`b.ResetTimer()` 与包级 `sink` 变量防编译器死代码消除。
   - 严禁通过 `import _ "net/http/pprof"` 把 `/debug/pprof` 暴露到公网业务端口；`pprof` 必须独立挂载到仅绑定本地/内网地址（如 `127.0.0.1:6060`）的 `http.ServeMux`。
   - 发起高并发 HTTP 请求时必须全局复用调优后的 `*http.Client`（调大 `MaxIdleConnsPerHost`），每次请求均显式排空并关闭 `resp.Body`，且严禁多协程共享同一个 `bytes.Reader`。
   - 所有交付代码必须通过 `go vet ./...` 与 `go test -race ./...` 零警告、零竞态验收。
```

---

## 第三部分：AI 生成 Go 代码 5 分钟闪电审查清单（Stage 0–1 必查 12 项）

当你让 AI 写完一段 Go 后端代码后，按下面 12 个“雷达关键词”快速扫一遍，5 分钟就能揪出 95% 的上线必炸 Bug：

| # | 代码里看到这个信号（立刻警觉！） | 潜在致命风险 | 你给 AI 的一句精准返工指令 |
| :--- | :--- | :--- | :--- |
| **1** | `go func() { ... ch <- res }()` 且 `ch` 是无缓冲通道 | 调用方超时离开后，子协程永久卡死造成 **Goroutine 泄漏** | “把 `ch` 改为容量 1 的有缓冲通道，或用 `select` 监听 `ctx.Done()`，并补零泄漏单测。” |
| **2** | `ctx, cancel := context.WithTimeout(...)` 下方没写 `defer cancel()` | 父 Context 长期持有子 Timer 与引用，触发资源泄漏 | “紧跟在 `WithTimeout` 下一行补 `defer cancel()`，并通过 `go vet` 检查。” |
| **3** | `type Service struct { ctx context.Context }` | 违反 Go 官方规范，跨请求串上下文或提前取消失效 | “从结构体删除 `ctx` 字段，改为作为每个方法的第一个参数显式传入。” |
| **4** | `mu.RLock()` 内部出现 `hits++`、修改 `map` 或移动链表节点 | 多核并发修改共享状态，触发致命 **Data Race** | “临界区存在状态写入，请将 `RLock()` 替换为排他锁 `Lock()` 并跑 `go test -race`。” |
| **5** | `for { select { case <-time.After(...): } }` | 高频循环每轮泄露一个未到期 Timer 对象直到超时 | “改用循环外复用 `time.NewTimer` + `Reset` + `defer timer.Stop()`。” |
| **6** | `for _, item := range items { defer f.Close() }` | `defer` 到函数结束才执行，循环内句柄瞬间耗尽 | “把单次文件/连接操作抽成独立子函数或匿名函数，让 `defer` 在每轮迭代结束即触发。” |
| **7** | `var err *MyError; ... return err`（函数签名返回 `error`） | **带类型的 `nil` 接口陷阱**：外层 `if err != nil` 恒为 `true`！ | “无错误路径请显式 `return nil`，绝不返回具体指针类型的零值变量。” |
| **8** | 热循环内出现 `regexp.MustCompile(...)` 或 `s += x` | CPU 飙升 50 倍 + 疯狂堆分配拖垮 GC | “将正则提到包级预编译或改用 `strings` 扫描；字符串拼接改用预分配的 `strings.Builder`。” |
| **9** | `for _, task := range tasks { go do(task) }` | 任务数激增时瞬间开数万协程打爆内存与下游连接池 | “改用固定并发度的 Worker Pool 或 `errgroup.SetLimit(N)` 施加背压。” |
| **10** | `import _ "net/http/pprof"` 配合公网 `http.ListenAndServe(":8080", nil)` | 公网暴露 `/debug/pprof`，严重信息泄露与 DoS 隐患 | “删除匿名导入，为 `pprof` 单独创建 `ServeMux` 并仅绑定 `127.0.0.1:6060`。” |
| **11** | 测试代码里写死 `time.Sleep(100 * time.Millisecond)` 等并发结果 | CI 环境下成为间歇性挂掉的 Flaky Test | “改用 Channel、`sync.WaitGroup` 或带超时的短轮询同步。” |
| **12** | Benchmark 函数缺少 `b.ResetTimer()` 或丢弃被测函数返回值 | 基准数据被初始化污染或被编译器死代码消除失真 | “补齐 `b.ReportAllocs()`、`b.ResetTimer()` 与包级 `sink` 变量。” |

---

## 第四部分：Stage 2 核心术语与边界口诀速查表（后端工程化 / PG / Redis / 安全）

### 4.1 HTTP 服务端、Gin 生产架构与 Clean Architecture

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **一连接一 Goroutine + `netpoller`** | Go 为每条 TCP 连接派一个 2KB 轻量协程，网络阻塞时由底层 `epoll`/`IOCP` 自动切换 | 同步代码的直觉 + 异步非阻塞的高并发，摆脱 Node Event Loop 阻塞焦虑 | 永远给 `*http.Server` 配齐四大超时；绝不裸跑 `http.ListenAndServe` [01](../02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md) |
| **优雅停机（Graceful Shutdown）** | 收到 `SIGINT`/`SIGTERM` 后停止接新连接，并给在途请求留出有界超时完成收尾 | 类似 PM2 / Uvicorn 平滑重启，Go 需显式编排 | 用 `signal.NotifyContext` + `srv.Shutdown(shutdownCtx)`，按依赖反序关闭资源 [01](../02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md) |
| **`gin.New()` 与 `sync.Pool` 复用 `*gin.Context`** | Gin 通过对象池复用请求上下文，并实现 `http.Handler` 无缝接入标准库超时与停机 | 对应 Express/FastAPI 路由层，但不替代 Clean Arch | **禁用 `gin.Default()` 与 `r.Run()`**；`c.Abort` 后必紧跟 `return`；严禁把 `*gin.Context` 传进异步子协程 [02](../02-backend-engineering/02-gin-production-architecture.md) |
| **务实版 Clean Architecture & 手动 DI** | 按 Handler → Service → Repository 分层，在 `main.go`（Composition Root）用构造函数显式注入小接口 | 告别 NestJS 反射 IoC 容器魔法，编译期消灭依赖漏配 | 领域层严禁 `import` Gin / SQL 驱动；接口由**消费方**定义 [02](../02-backend-engineering/02-gin-production-architecture.md) |

### 4.2 PostgreSQL 工程化、事务并发与百万级大表调优

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Process-per-Connection & `pgxpool`** | PG 每条连接对应一个独立 OS 后端进程（约 5~10MB），连接池是保护 DB 的“银行叫号机” | 替代 Prisma 隐式池；Go 中全局单例 `*pgxpool.Pool` | `MaxConns` 不是越大越好（通常 10~30）；必配 `statement_timeout` 与 `idle_in_transaction_session_timeout` [03a](../02-backend-engineering/03a-postgresql-basics-and-pgx-sqlc.md) |
| **`golang-migrate` & `sqlc`** | 版本化纯 SQL `up/down` 迁移 + 编译期解析原生 SQL 生成零反射强类型 Go 代码 | 对比 Prisma/SQLAlchemy 运行时 ORM 魔法，更可控透明 | 金钱一律 `BIGINT` 存分（Go `int64`）；查无结果判 `errors.Is(err, pgx.ErrNoRows)` [03a](../02-backend-engineering/03a-postgresql-basics-and-pgx-sqlc.md) |
| **WAL 预写日志（Write-Ahead Logging）** | `COMMIT` 时先顺序追加落盘日志再异步刷随机数据页，兼顾毫秒级性能与断电不丢数据 | 掌柜先记顺序流水本，打烊再慢慢誊写分类总账 | 保障 ACID 中 **D（持久性）** 的底层基石 [03b](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) |
| **MVCC（多版本并发控制）与 `VACUUM`** | 更新不覆盖旧行而是追加新版本（`xmin`/`xmax`/`ctid`），让读不阻塞写、写不阻塞读；`Autovacuum` 回收死元组 | 类似 Git Commit 不可变版本链与快照检出 | **默认事务不是全局互斥锁！** 僵尸长事务（`idle in transaction`）会阻塞 `Autovacuum` 导致表膨胀 [03b](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) |
| **悲观行锁 / 乐观锁 / 固定锁序防死锁** | `SELECT ... FOR UPDATE` 写前排队锁行；`WHERE version = $old` 无锁 CAS；双向转账按 `id` 从小到大加锁消灭环路等待 | 行锁类比 `sync.Mutex`；乐观锁类比 `atomic.CAS` | 高冲突秒杀/扣款优先原子条件更新或悲观锁；多行加锁必按固定全局顺序防 `SQLSTATE 40P01` 死锁 [03b](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) |
| **B-Tree 联合索引 & 最左前缀原则** | 8KB 页多路平衡树（3 层管千万行）；联合索引遵循**等值列在前、范围/排序列在后** | 通讯录先按姓再按名排序，跳过最左列无法二分定位 | 严禁在索引列上套函数/运算；线上给大表加索引铁律必须写 **`CREATE INDEX CONCURRENTLY`** [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |
| **回表（Heap Fetch）与 `INCLUDE` 覆盖索引** | 索引叶子页缺字段时跳回主表捞数据的随机 I/O；`INCLUDE` 把展示列附在叶子页实现 `Index Only Scan` | 目录里直接抄好了价格和摘要，不用翻回正文页 | 配合 `VACUUM` 刷新 **Visibility Map** 才能做到真正的 `Heap Fetches: 0`；警惕 `SELECT *` 破坏覆盖扫描 [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |
| **`EXPLAIN (ANALYZE, BUFFERS)`** | 查看真实执行计划、扫描方式、耗时与读取 8KB 页数（`shared hit/read`）的唯一权威手段 | 后端 SQL 世界的 DevTools Performance 面板 | `ANALYZE` 会**真实执行 SQL**，测写语句必包 `BEGIN ... ROLLBACK`；优先盯 `Buffers` 页数而非单次抖动耗时 [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |
| **游标分页（Keyset Pagination）** | 用 `(created_at, id) < ($2, $3)` 在 B-Tree 精准二分定位起点，取代越翻越慢的 `OFFSET` | 替代 `arr.slice(offset)` 思维，支持零漂移海量翻页 | 必须加唯一主键 `id` 打破时间戳平局，并用 Base64URL 封装不透明游标；大结果集导出必按游标分批防 OOM [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |
| **`pg_stat_statements`** | PG 内核级慢 SQL 统计扩展，自动归一化 SQL 模板并记录 `calls`、`mean_exec_time`、`total_exec_time` | 线上数据库“黑匣子”慢查询排行榜 | 排障优先按 **`total_exec_time`** 抓“高频中等慢 SQL”，别只盯着一天跑 1 次的报表 [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |

### 4.3 Redis 高并发缓存与后端安全鉴权

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Redis 单线程执行 + I/O 多路复用** | 纯内存 + 单线程原子顺序执行命令 + `epoll` 多路复用（6.0+ 仅网络读写多线程） | 与 Node.js Event Loop 一脉相承，极怕慢命令阻塞主线程 | **线上严禁 `KEYS *`**（改 `SCAN`）与制造 BigKey；批量删大 Key 用异步 `UNLINK` [04a](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md) |
| **Cache-Aside（旁路缓存）** | 读先查缓存未命中回源 DB；写操作**先更新 DB，再删除（DEL）缓存** | 防止“先删缓存”或“直接覆写缓存”在并发交错下残留永久脏数据 | 所有缓存必配带抖动的 TTL 兜底；用 `Pipeline` 把 N 次 RTT 压缩为 1 次（非事务原子） [04a](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md) |
| **缓存穿透 / 击穿 / 雪崩** | **穿透**：查不存在的 Key；**击穿**：1 个热点 Key 过期引发并发惊群；**雪崩**：大批 Key 同时过期或宕机 | 三个不同维度打垮 DB 的连锁故障 | **穿透**用空值占位短 TTL/布隆；**击穿**用 `singleflight`（加 `WithoutCancel`+值拷贝）；**雪崩**用 TTL 随机抖动 [04a](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md) |
| **慢哈希（`bcrypt` / `argon2id`）+ Salt** | 自带随机盐且故意消耗数十毫秒 CPU 的不可逆密码摘要算法 | 彻底告别裸 `MD5`/`SHA-256` 被 GPU 彩虹表秒破 | 密码结构体字段必加 `json:"-"`；`bcrypt` 显式校验长度 `<= 72` 字节 [04b](../02-backend-engineering/04b-jwt-rbac-and-web-security.md) |
| **JWT 双 Token + 轮转与黑名单吊销** | 短命 Access（15m）+ Redis 剩余寿命黑名单 + 长命 Refresh（7d）一次性轮转防盗用重放 | 补齐纯无状态 JWT“无法登出/踢人”的致命短板 | Payload 是明文绝不存隐私；验签强制 **`alg` 白名单**防 `none` 攻击 + **`hmac.Equal`** 防时序攻击 [04b](../02-backend-engineering/04b-jwt-rbac-and-web-security.md) |
| **RBAC 与水平越权（IDOR）** | 认证 AuthN（`401` 你是谁）与授权 AuthZ/RBAC（`403` 你能干嘛）分层；IDOR 是普通用户改 ID 偷看他人数据 | 前端隐藏按钮毫无安全性，后端必须逐接口校验归属权 | 个人资源 SQL `WHERE` 必锁死 `AND user_id = $claims_sub`，绝不信任客户端传来的 `user_id` [04b](../02-backend-engineering/04b-jwt-rbac-and-web-security.md) |

---

## 第五部分：可直接复制给 AI 的 Go 工程红线约束清单（Stage 2 追加版）

> 编写任何 HTTP/Gin、PostgreSQL、Redis 或认证鉴权相关 Go 代码时，请把本块追加到 Stage 0–1 红线下方一同喂给 AI：

```markdown
### Go 后端工程、PostgreSQL、Redis 与安全红线（Stage 2 强制约束）

5. **HTTP / Gin 与分层架构**
   - 严禁使用 `http.ListenAndServe`、`gin.Default()` 或 `r.Run()`；必须通过 `gin.New()` + 显式配置四大超时（`ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout`/`IdleTimeout`）的 `*http.Server` + `signal.NotifyContext` 优雅停机启动。
   - Gin 中间件拦截请求调用 `c.Abort*` 后下一行必须立刻 `return`；严禁把 `*gin.Context` 传入异步 Goroutine（必须提前拷贝所需只读值并使用独立上下文）。
   - 遵循务实版 Clean Architecture：领域层与 Service 层严禁依赖 Gin / 数据库具体驱动，通过消费方小接口与 `main.go` 手动构造函数 DI 组装。

6. **PostgreSQL 事务、锁与百万级大表性能**
   - 全局复用 `*pgxpool.Pool`，合理限制 `MaxConns`（通常 10~30），必须配置 `statement_timeout` 与 `idle_in_transaction_session_timeout` 防僵尸长事务阻塞 `Autovacuum`。
   - 严禁假设 `BEGIN ... COMMIT` 能防并发超卖：扣款/扣库存必须使用原子条件更新、`SELECT ... FOR UPDATE` 悲观行锁或 `version` 乐观锁；多行加锁必须严格按固定全局顺序（如 `id ASC`）防止死锁（`40P01`）。
   - 严禁给百万级列表接口写深分页 `LIMIT ... OFFSET ...` 或盲目附带全表精确 `SELECT COUNT(*)`：一律优先采用游标分页 `(created_at, id) < ($2, $3)`（Base64URL 不透明游标）。
   - 严禁在热查询中使用 `SELECT *` 破坏 `INCLUDE` 覆盖索引；严禁在索引列上套函数或算术运算；线上给已有大表建索引迁移脚本必须使用 `CREATE INDEX CONCURRENTLY`。
   - 批量导出/处理大结果集严禁一次性 `CollectRows` 加载全表进内存，必须采用游标分批短查询流式处理保持 `O(batchSize)` 恒定内存。

7. **Redis 缓存高并发护栏**
   - 必须为 `*redis.Client` 显式配置连接池与 `Dial/Read/WriteTimeout`，清晰区分 `errors.Is(err, redis.Nil)`（正常 Miss）与网络故障。
   - Cache-Aside 写路径遵循“先更新数据库，再删除缓存”；所有缓存 Key 必须设置 `baseTTL + randomJitter` 防缓存雪崩。
   - 面向公网的核心读接口必须落地防穿透（参数校验 + 短 TTL 空值占位）与防击穿（`singleflight.Group`）；`singleflight` 回调内必须使用 `context.WithoutCancel(ctx)` + 独立短超时，并返回结构体值拷贝防止共享指针 Data Race。
   - 线上严禁使用 `KEYS *`（必须改用 `SCAN`）与制造 BigKey；缓存与重要状态（锁/Token）避免混用 `allkeys-lru` 淘汰策略。

8. **认证、鉴权与 Web 安全底线**
   - 密码必须用 `bcrypt` 或 `argon2id` 慢哈希入库，结构体密码字段必须标记 `json:"-"`；登录错误不区分“用户不存在”与“密码错误”。
   - JWT 密钥必须从环境变量注入且启动校验长度 >= 32 字节；验签必须强制锁定算法白名单（防 `alg:none` / 算法混淆）、使用常量时间签名比对、强校验 `typ`（`access` vs `refresh`）与过期时间，并结合 Redis 黑名单/Refresh 轮转支持即时吊销与重放检测。
   - 严格区分 `401 Unauthorized`（未认证）与 `403 Forbidden`（无权限）；所有个人数据读写必须使用来自已验签 Context 的 `userID` 做 SQL 归属权过滤，杜绝水平越权（IDOR）。
   - 100% 使用参数化 SQL（`$1` / `sqlc`）；动态 `ORDER BY` 列名必须走代码级 `switch` 白名单；严禁在 `AllowCredentials: true` 时配置 `CORS AllowOrigins: "*"`。
```

---

## 第六部分：AI 生成 Go 代码 5 分钟闪电审查清单（Stage 2 新增必查 #13 ~ #24）

| # | 代码里看到这个信号（立刻警觉！） | 潜在致命风险 | 你给 AI 的一句精准返工指令 |
| :--- | :--- | :--- | :--- |
| **13** | `r := gin.Default(); r.Run(":8080")` | 无 HTTP 超时易遭 Slowloris 攻击、无优雅停机发布腰斩请求 | “改用 `gin.New()` + 带四大超时的 `*http.Server` + `signal.NotifyContext` 优雅停机。” |
| **14** | `go func() { log(c.ClientIP()) }()`（在 Gin Handler 里把 `c` 传进协程） | `*gin.Context` 经 `sync.Pool` 复用，异步读写触发严重串数据与 Data Race | “在开协程前先提取所需的字符串/值副本，并使用独立带超时的 `context.WithoutCancel`。” |
| **15** | `BEGIN` → `SELECT balance` → Go 里 `if balance >= amt` → `UPDATE` | **典型 MVCC 并发超卖 / 更新丢失**，高并发资金必穿仓 | “改用 `SELECT ... FOR UPDATE` 悲观行锁、原子条件更新 `WHERE balance >= $1` 或乐观锁 `version` CAS。” |
| **16** | `LIMIT $1 OFFSET $2` + 顺手一条 `SELECT COUNT(*)` | 百万级大表深分页 `O(offset)` 拖死数据库 CPU 与 I/O | “改为 Keyset 游标分页 `(created_at, id) < ($2, $3)` 并用 Base64URL 封装 `next_cursor`，移除精确全表 `COUNT(*)`。” |
| **17** | `WHERE DATE(created_at) = $1` 或大表迁移里裸写 `CREATE INDEX` | 索引列套函数导致全表扫描；裸建索引在高峰期锁死整张表写入 | “日期条件改写为闭开区间 `>= $1 AND < $2`；已有大表建索引迁移必须加 `CONCURRENTLY`。” |
| **18** | `SELECT * FROM orders`（无 `LIMIT` 直接 `CollectRows`） | 破坏 `INCLUDE` 覆盖索引疯狂回表，且大表全拉直接触发 Go OOMKill | “只 `SELECT` 必要列配合覆盖索引；批量处理改用游标分批流式读取。” |
| **19** | `rdb.Keys(ctx, "prefix:*")` 或 `rdb.Set(ctx, k, v, 0)` | `KEYS *` 阻塞 Redis 单线程引发全站超时；无 TTL 撑爆 Redis 内存 | “禁止 `KEYS *`，改用 `SCAN` + `UNLINK`；所有缓存必须设置带随机抖动的 TTL。” |
| **20** | `sfGroup.Do(key, func() { return db.Get(ctx, id) })` 直接透传请求 `ctx` 并返原指针 | 首个请求取消连坐全员报错；多协程共享 `*Struct` 触发 Data Race | “回调内改用 `context.WithoutCancel(ctx)` + 独立超时，返回结构体值拷贝。” |
| **21** | `rdb.Del(ctx, k)` 写在 `db.Update(...)` 之前，或未区分 `redis.Nil` | 并发读回填旧值导致永久脏缓存；缓存 Miss 被当成 500 报错 | “改为先更新 DB 再删缓存；用 `errors.Is(err, redis.Nil)` 显式区分缓存未命中与网络异常。” |
| **22** | `sha256.Sum256([]byte(password))` 或用户 Struct 密码字段无 `json:"-"` | 脱库后被 GPU 彩虹表秒破；接口序列化直接泄漏密码哈希 | “改用 `golang.org/x/crypto/bcrypt` 慢哈希，并给 `PasswordHash` 加上 `json:\"-\"` 标签。” |
| **23** | `jwt.Parse(...)` 未限定签名算法白名单，或硬编码 `"secret"` 弱密钥 | 存在致命 `alg:none` / 算法混淆绕过与离线爆破风险 | “密钥从环境变量读取且校验 `>= 32` 字节；验签强制加 `WithValidMethods([]string{\"HS256\"})` 并校验 `typ` 与吊销黑名单。” |
| **24** | `GET /orders/:id` 只按 `id` 查库，或用 `fmt.Sprintf` 拼 `ORDER BY %s` | **水平越权（IDOR）**偷看他人订单；动态排序引发 **SQL 注入** | “SQL `WHERE` 必须从 JWT Context 绑定 `AND user_id = $2`；动态排序改为 `switch` 固定白名单映射。” |
