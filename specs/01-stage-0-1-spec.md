# 01 — Milestone 1 交付规格（Stage 0 + Stage 1 + 项目一 `GoPulse`）

> **阶段目标**：帮助 3 年前端（TS/Python）学员彻底完成向 Go 的思维切换，夯实内存模型、类型系统、错误处理、并发编程（GMP/Channel/sync/Context）、测试与 `pprof` 性能调优内功，并通过纯标准库高并发项目 `GoPulse` 完成实战验收。

---

## 任务拆解清单（共 7 个小任务，逐个按三阶段闭环交付）

### `M1-T1`：Stage 0 — 环境搭建与 TS/Python → Go 心智速通
- **产出文件**：
  - `docs/00-onboarding/01-dev-environment-setup.md`
  - `docs/00-onboarding/02-ts-python-to-go-bridge.md`
- **必覆盖核心点**：
  - Windows 下 Go 1.23+、VS Code (`gopls` + Delve)、`golangci-lint`、Docker Desktop（32GB 宿主机推荐内存配置）完整验收步骤。
  - TS / Python / Go 三语对照表（类型、包导出、零值、多返回值、defer、循环、接口、异步心智预览）与“前两周必踩 10 坑”。
  - 包含一个可实际运行的“TS 异步聚合脚本 → 地道 Go 改写”对比实操。
- **验收门禁**：完全不懂 Go 的前端工程师按文档从零配好环境并跑通第一个 Go 测试；无前置知识断层。

### `M1-T2a`：Stage 1A（上）— Go 零基础完整语法基石与内存/指针/方法 + Mini-Lab 0
- **产出文件**：
  - `docs/01-go-internals/00a-syntax-basics-types-and-control-flow.md`
  - `docs/01-go-internals/00b-functions-closures-defer-and-structs.md`
  - `docs/01-go-internals/01-memory-values-pointers.md`
  - `docs/01-go-internals/labs/lab00-syntax-basics/`（含可运行语法基石 Demo、内存对齐与指针/接收者验证测试）
- **必覆盖核心点**：
  - 程序结构、`package`/`import`、`init()` 执行顺序、导出规则、`var`/`:=`/零值/块作用域、`const` 无类型常量与 `iota` 枚举。
  - 全部基本数据类型、强类型显式转换（`string(65)` 陷阱 vs `strconv`）、类型定义 vs 类型别名、运算符、`if`/`for`/`for range`（含 Go 1.22 特性）/`switch`/标签跳转、`fmt` 格式化动词。
  - 函数全语法（多返回值、命名返回值、可变参数 `...T`、闭包变量捕获、`defer` 立即求值 vs 闭包求值）、定长数组 `[N]T`、Struct 基础全语法（字面量/匿名/可比较性/Tag/构造函数）与 `encoding/json` 基础。
  - 值语义 vs 指针（`&`/`*`、`new` vs `make`）、Struct 内存对齐（`unsafe.Sizeof` 实测）、方法与值/指针接收者决策铁律。
- **验收门禁**：`lab00` 全部通过 `go vet ./...` 与 `go test -v ./...`（支持 `-race` 时同步验证）；基础偏弱的零 Go 学员仅凭本批文档即可从零掌握除并发外的 Go 基础语法并跑通所有 Demo。

### `M1-T2b`：Stage 1A（下）— Slice/Map/String 底层、组合/接口/泛型与错误处理 + Mini-Lab 1
- **产出文件**：
  - `docs/01-go-internals/02a-slice-internals.md`
  - `docs/01-go-internals/02b-map-string-utf8-internals.md`
  - `docs/01-go-internals/03a-composition-and-interfaces.md`
  - `docs/01-go-internals/03b-generics-and-practical-patterns.md`
  - `docs/01-go-internals/04-error-handling-philosophy.md`
  - `docs/01-go-internals/labs/lab01-slice-map-interface/`（含可运行故障复现代码 + 修复测试）
- **必覆盖核心点**：
  - Slice 三元组（`ptr/len/cap`）内存图、扩容规律与共享底层数组污染、Full Slice Expression `s[a:b:c]`、`copy` 与 `slices` 包、`nil` 切片 vs 空切片（含 JSON 差异）。
  - `map` 基本操作与底层桶结构、随机遍历、并发读写 Fatal Panic、`maps` 包；`string` 不可变底层、`[]byte`/`rune` 与 UTF-8、`strings.Builder`。
  - Struct 嵌套组合与方法提升、隐式 Interface、“消费方定义小接口”解耦、类型断言与 Type Switch、`iface`/`eface` 与著名的 `nil` 接口陷阱、编译期接口校验。
  - Go 泛型函数/类型/约束（`any`/`comparable`/联合/`~T`）、类型推导与克制使用准则。
  - Error-as-Value、Sentinel Error、自定义 Error、`%w` 错误链、`errors.Is`/`errors.As`/`errors.Join`、`panic`/`recover` 红线。
- **验收门禁**：`lab01` 所有测试通过 `go vet ./...` 与 `go test -v ./...`（及 `-race` 验证）；学员能清晰画出 Slice 共享内存图、解释 `nil` 接口为何不等于 `nil`，并独立完成消费方小接口重构与错误链处理。

### `M1-T3a`：Stage 1B（上）— 并发起步、GMP 调度与 Channel 并发模式 + Mini-Lab 2
- **产出文件**：
  - `docs/01-go-internals/05-goroutine-and-gmp-scheduler.md`
  - `docs/01-go-internals/06a-channel-basics-and-select.md`
  - `docs/01-go-internals/06b-concurrency-patterns-and-worker-pool.md`
  - `docs/01-go-internals/labs/lab02-worker-pool/`（含无缓冲/有缓冲阻塞与关闭基础演示 + 手写带背压与错误收集的 Worker Pool）
- **必覆盖核心点**：
  - 零基础铺垫进程/线程/协程本质，再通过图解深入 GMP 调度模型（深度对比 JS 单线程 Event Loop）。
  - 零基础 Channel 全语法（无缓冲 vs 有缓冲阻塞规则、死锁复现、关闭原则“谁写谁关”、单向通道、`select` 多路复用与超时控制）。
  - 四大工程并发模式：Worker Pool、Pipeline、Fan-in/Fan-out、Or-Done 与背压思维。
- **验收门禁**：`lab02` 全部通过 `go vet ./...` 与 `go test -v -race ./...`；无并发基础的学员能讲清“无缓冲 Channel 为何会死锁”以及“Worker Pool 如何限制并发度与实现背压”。

### `M1-T3b`：Stage 1B（下）— 共享内存竞态、`sync` 原语与 Context 生命周期 + Mini-Lab 3
- **产出文件**：
  - `docs/01-go-internals/07-sync-primitives-and-memory-model.md`
  - `docs/01-go-internals/08-context-propagation-and-lifecycle.md`
  - `docs/01-go-internals/labs/lab03-concurrent-lru/`（故意含竞态的并发 LRU Cache + `-race` 抓虫修复 + Context 取消无泄漏验证）
- **必覆盖核心点**：
  - 零基础图解多核 CPU 缓存与数据竞态（Data Race）本质、Happens-Before 直观理解、`-race` 检测原理。
  - `sync.Mutex`/`RWMutex`/`WaitGroup`/`Once`/`Pool`、`sync/atomic` 与 `errgroup` 的正确用法与选型边界。
  - `context.Context` 树形取消、`WithCancel`/`WithTimeout`/`WithDeadline`/`WithValue` 反模式与防止 Goroutine 泄漏铁律。
- **验收门禁**：`lab03` 修复版 100% 通过 `go test -race ./...`，且提供故障复现开关让学员亲眼见到 `-race` 报警输出，并验证取消后无残余 Goroutine 泄漏。

### `M1-T4`：Stage 1C — 测试、逃逸分析、GC 与 `pprof` 故障排查实验
- **产出文件**：
  - `docs/01-go-internals/09-testing-benchmark-fuzzing.md`
  - `docs/01-go-internals/10a-escape-analysis-and-gc.md`
  - `docs/01-go-internals/10b-pprof-and-trace-troubleshooting.md`
  - `docs/01-go-internals/labs/lab04-pprof-troubleshooting/`（故意埋入 CPU 热点 + 频繁堆分配 + Goroutine 泄漏的本地服务 + 修复对照版）
  - 初始化 `docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md`（写入 Stage 0–1 解锁的 Go/并发核心术语表 + 可直接复制给 AI 的 Go 并发与内存红线清单）
- **必覆盖核心点**：
  - 表格驱动测试、`t.Parallel()`、`httptest`、Benchmark 内存分配指标（`B/op`, `allocs/op`）、Fuzzing。
  - 栈/堆内存与逃逸分析实操（`go build -gcflags="-m"`）、GC 三色标记直观图解（`10a`）。
  - 一步步可复制的 `go tool pprof`（CPU/Heap/Goroutine）与 `go tool trace` 采样定位与优化闭环（`10b`）。
- **验收门禁**：文档包含一步步可复制的 `pprof` 采样与解读命令（兼容 Windows PowerShell），学员按步骤能亲眼看到优化前后的 `allocs/op` 与 Goroutine 数量对比；完成 Stage 1 架构术语与 AI 红线清单沉淀。

### `M1-T5`：项目一 `projects/01-gopulse`（高并发 HTTP 压测与巡检引擎）
- **产出文件**：
  - 完整可运行 Go 项目 `projects/01-gopulse/`（符合 `docs/design/02-projects-architecture.md` 模块划分）
  - `projects/01-gopulse/README.md`（使用手册、压测与巡检模式示例、性能调优实验步骤）
  - `projects/01-gopulse/docs/architecture.md`（并发流水线设计与关键代码导读）
  - `projects/01-gopulse/docs/adr/001-transport-and-pool-tuning.md`
- **功能与工程验收标准**：
  - 支持压测模式（`-c` 并发数、`-n` 总请求数 / `-d` 持续时长、`--rate` QPS 限速、`--timeout` 单请求超时、`--json` 报告输出、`--pprof` 开启 `:6060` 调试）。
  - 支持巡检模式（持续探测目标 URL、自定义周期与连续失败阈值告警）。
  - 内置针对本地测试服务的自测套件，`go vet ./...` 与 `go test -race ./...` 100% 通过，Ctrl+C 优雅停止并打印阶段报告。
