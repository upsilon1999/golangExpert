# 01 — 全量自学课程大纲（Stage 0 ~ Stage 4）

> 本文档精确规划 `docs/` 下每一篇自学文档的目录位置、核心知识点、TS/Python 映射锚点、配套实验以及学完后的检验标准。后续每个小任务的编写必须严格对齐本大纲。

---

## Stage 0：环境底座与思维切换（`docs/00-onboarding/`）

| 文档文件 | 核心知识点 | TS / Python 心智锚点 | 动手验证 / 检验标准 |
| :--- | :--- | :--- | :--- |
| `01-dev-environment-setup.md` | Go 1.23+ 安装、GOPATH/GOMODCACHE、Go Modules、Go Workspace、VS Code + `gopls` + Delve 断点调试、`golangci-lint`、Docker Desktop（32GB 内存推荐配额） | `npm/pnpm` & `venv/poetry` vs `go.mod/go.sum`；ESLint vs `golangci-lint` | 本机成功运行 `go version`、`go test`、VS Code 断点调试和 `docker info` |
| `02-ts-python-to-go-bridge.md` | 包可见性（大小写）、强静态类型与零值、多重返回值、`defer` 栈顺序、为什么 Go 没有 `class`/`try-catch`/`while`/三元运算符 | 逐项给出 TS + Python + Go 三栏对照代码，拆解“前端/Python 工程师写 Go 前两周必踩的 10 个坑” | 独立将一段 60 行 TS 异步数据聚合脚本改写为地道 Go 代码并通过测试 |

---

## Stage 1：Go 语言本质、并发编程与运行时内核（`docs/01-go-internals/`）

### 1A：零基础完整语法、类型系统、内存布局与错误处理
| 文档文件 | 核心知识点 | TS / Python 心智锚点 | Mini-Lab / 检验标准 |
| :--- | :--- | :--- | :--- |
| `00a-syntax-basics-types-and-control-flow.md` | 程序入口与包/`import`/`init()` 顺序、`var`/`:=`/零值/作用域、`const` 无类型常量与 `iota`、全部基础数据类型与显式转换（`string(65)` 坑 vs `strconv`）、类型定义 vs 类型别名、运算符、`if`/`for`/`for range`（含 Go 1.22 特性）/`switch`/标签跳转、`fmt` 格式化动词 | 从零讲透 Go 完整基础语法，消除 TS/Python 迁移过程中的语法盲区与真值/隐式转换惯性 | **Mini-Lab 0**：跑通语法基石演练测试（`iota` 位掩码、类型转换、`for range`、Type Switch、`fmt`/`strconv`） |
| `00b-functions-closures-defer-and-structs.md` | 函数签名、多返回值、命名返回值与裸返回坑、可变参数 `...T`、一等公民函数与闭包变量捕获、`defer` 完整语义（LIFO + 参数立即求值 vs 闭包求值 + 命名返回值交互）、固定数组 `[N]T`、Struct 基础语法/匿名结构体/可比较性/Tag/构造函数、`encoding/json` 基础 | 对比 JS 箭头函数闭包、`try-finally`、Python `with` 与对象字面量，掌握 Go 函数与结构体工程惯用法 | **Mini-Lab 0**：验证闭包捕获、`defer` 立即求值 vs 闭包延迟求值、Struct 比较与 JSON 序列化规则 |
| `01-memory-values-pointers.md` | 值传递本质、指针语法 `&`/`*` 与安全边界、`new` vs `make`、Struct 内存对齐（`unsafe.Sizeof` 实测）、方法接收者（值接收者 vs 指针接收者的选择铁律） | JS 对象总是传引用 vs Go 一切皆值拷贝 | 画出指针与值拷贝的内存图；实测 Struct 内存对齐；修正常见接收者混用 Bug |
| `02a-slice-internals.md` | 数组到切片演进、Slice 三元组（`ptr/len/cap`）、扩容机制与**共享底层数组污染**、Full Slice Expression `s[a:b:c]`、`copy` 与 `slices` 标准库包、`nil` 切片 vs 空切片（含 JSON 差异） | JS `Array.slice()` 返回新数组 vs Go `s[a:b]` 共享底层内存 | **Mini-Lab 1**：复现并修复 Slice 共享底层数组污染与内存泄漏 |
| `02b-map-string-utf8-internals.md` | Map 基本操作（comma-ok、`delete`、随机遍历）、底层哈希桶结构与**并发读写 Fatal Panic**、`maps` 标准库包、`string` 不可变底层结构、`[]byte`/`rune` 与 UTF-8 编码、`strings.Builder` 性能对比 | Python `dict` 保序 vs Go `map` 顺序随机；JS UTF-16 `length` vs Go UTF-8 字节长度 | **Mini-Lab 1**：复现并修复 Map 并发写崩溃，正确处理多语言 UTF-8 字符串 |
| `03a-composition-and-interfaces.md` | Struct 嵌套组合与方法提升、**隐式 Interface**（消费方定义小接口）、类型断言 `v, ok := x.(T)` 与 Type Switch、`iface`/`eface` 与著名的 **`nil` 接口陷阱**、编译期接口校验 `var _ I = (*T)(nil)` | TS 结构化类型与鸭子类型 vs Go 隐式接口；组合优于继承与依赖反转 | **Mini-Lab 1**：复现 `nil` 接口陷阱；重构紧耦合服务，用“消费方小接口”实现可 Mock 单元测试 |
| `03b-generics-and-practical-patterns.md` | Go 1.18+ 泛型函数与泛型类型、类型约束（`any`/`comparable`/联合类型/`~T` 近似约束）、类型推导、泛型 vs Interface 的选型边界与克制使用准则 | 对比 TS 类型体操泛型（编译期擦除）vs Go 务实运行时泛型 | 编写可复用的通用泛型工具函数并辨析“何时该用泛型、何时该用接口” |
| `04-error-handling-philosophy.md` | `error` 接口本质、Sentinel Error、自定义 Error 类型、`fmt.Errorf("%w")` 包装链、`errors.Is`/`errors.As`/`errors.Join`、`panic`/`recover` 的严格边界与恢复实战 | JS/Python `try-catch` 异常栈 vs Go 显式控制流；为什么绝不用 `panic` 做业务报错 | **Mini-Lab 1**：编写一套带错误码与根因链的分层错误处理模块并验证 `errors.Is`/`As` |

### 1B：并发编程核心（打破单线程心智）
| 文档文件 | 核心知识点 | TS / Python 心智锚点 | Mini-Lab / 检验标准 |
| :--- | :--- | :--- | :--- |
| `05-goroutine-and-gmp-scheduler.md` | 进程/线程/协程本质、**Go GMP 调度模型**（Work Stealing、系统调用阻塞切换、栈动态扩缩容）、为什么能轻松起 10 万个 Goroutine | 深度对比 JS 单线程 Event Loop + 微任务队列 vs Go M:N 多核并行调度 | 画清 GMP 调度流转图，能口述“为什么阻塞操作不会卡死整个 Go 进程” |
| `06-channel-and-concurrency-patterns.md` | 无缓冲 vs 有缓冲 Channel、关闭原则（谁写谁关）、`select` 多路复用、**四大工程并发模式**：Worker Pool、Pipeline、Fan-in/Fan-out、Or-Done | 对比 JS `Promise.all`/`Promise.race`、Python `asyncio.Queue` | **Mini-Lab 2**：手写带背压和错误聚合的并发 Worker Pool |
| `07-sync-primitives-and-memory-model.md` | 数据竞态（Data Race）本质、`sync.Mutex`/`RWMutex`、`sync.WaitGroup`、`sync.Once`、`sync.Pool`、`atomic`、`errgroup`、Happens-Before 原则 | 解释前端几乎不会遇到的“多核 CPU 缓存可见性与非原子自增丢失” | **Mini-Lab 3**：用 `go test -race` 抓出并修复一个并发安全的 LRU Cache 中的竞态 Bug |
| `08-context-propagation-and-lifecycle.md` | `context.Context` 树形取消机制、`WithCancel`/`WithTimeout`/`WithDeadline`/`WithValue` 的正确用法与反模式、**防止 Goroutine 泄漏的黄金法则** | 对比前端 `AbortController` 取消 `fetch`，扩展到全链路函数调用树 | 改造阻塞任务支持上游取消与超时，验证无残余 Goroutine 泄漏 |

### 1C：测试、运行时与性能调优
| 文档文件 | 核心知识点 | TS / Python 心智锚点 | 排障实验 / 检验标准 |
| :--- | :--- | :--- | :--- |
| `09-testing-benchmark-fuzzing.md` | 表格驱动测试（Table-Driven Tests）、子测试、`httptest`、Mock 设计、Benchmark（`b.ReportAllocs()`）、Fuzz 模糊测试 | 对比 Jest/Vitest 与 Pytest；Go 内置工具链哲学 | 为并发模块写出覆盖率 > 85% 的表格驱动测试与基准对比 |
| `10-gc-escape-analysis-and-pprof.md` | 栈内存 vs 堆内存、**逃逸分析（`go build -gcflags="-m"`）**、三色标记 GC 原理、**`pprof`（CPU/Heap/Goroutine）与 `go tool trace` 实战** | 对比 V8 GC；让前端第一次亲眼看到每行代码产生的堆分配字节数 | **故障排查实验 1**：面对一个故意埋雷的慢接口（CPU 热点 + 内存飙升 + Goroutine 泄漏），用 `pprof` 定位并优化 10 倍性能 |

> **Stage 1 里程碑项目**：`projects/01-gopulse`（高并发 HTTP 压测与站点健康巡检引擎）

---

## Stage 2：现代 Go 后端工程化与数据底座（`docs/02-backend-engineering/`）

| 文档文件 | 核心知识点 | TS / Python 心智锚点 | 动手验证 / 检验标准 |
| :--- | :--- | :--- | :--- |
| `01-net-http-internals-and-graceful-shutdown.md` | TCP/HTTP/1.1 Keep-Alive、Go `net/http` 源码脉络（一连接一 Goroutine）、Go 1.22+ `ServeMux` 路由、中间件洋葱模型、`http.Client` 连接池复用陷阱（**忘记 Close Body 导致连接泄漏**）、OS 信号与优雅停机 | 对比 Koa/Express 洋葱中间件、`fetch` 与 Go `http.Client` 底层连接池差异 | 用纯标准库写出含日志/恢复/超时/优雅停机的 REST 服务 |
| `02-gin-production-architecture.md` | 从 `net/http` 平滑迁移到 **Gin**、Gin Radix Tree 路由原理、参数校验、统一响应与错误映射中间件、结构化日志 `log/slog`、配置管理、**务实版 Clean Architecture（Handler → Service → Repository）与手动依赖注入（DI）** | 对比 NestJS 装饰器 DI 与 Go 显式构造函数注入的架构取舍 | 搭建清晰的模块化目录边界，验证领域层零框架耦合 |
| `03-postgresql-internals-and-sqlc.md` | PostgreSQL 核心原理（B-Tree 索引、MVCC 快照、事务隔离级别 Read Committed vs Repeatable Read、死锁与行锁 `SELECT ... FOR UPDATE`）、**百万级大表慢查询优化专项**（联合索引最左前缀、回表与覆盖索引 `INCLUDE`、索引失效常见写法、`EXPLAIN (ANALYZE, BUFFERS)` 深度解读、**深分页 `OFFSET` 陷阱 → 游标分页 Keyset Pagination**、大表 `COUNT(*)` 与大结果集流式防 OOM、`pg_stat_statements` 定位 Top 慢 SQL）、`database/sql` 与 `pgxpool` 连接池调优、**`pgx/v5 + sqlc` 实战**与 Schema 迁移（`golang-migrate`） | 补齐前端工程师最缺的关系型数据库底层与大数据量调优心智；对比 Prisma/TypeORM 自动魔法 vs `sqlc` 编译期 SQL 校验 | 在本机 Docker PostgreSQL 灌入百万级测试数据，实操深分页/慢 SQL 诊断优化（秒级降毫秒级）及并发转账死锁复现修复 |
| `04-redis-caching-and-auth-security.md` | Redis 核心数据结构与单线程模型、Cache-Aside 旁路缓存模式、**缓存穿透/击穿/雪崩**成因与防御、JWT（Access + Refresh Token）与 RBAC 权限中间件、常见 Web 安全（SQL 注入、CORS、限流防刷） | 对比前端仅存 Token 到完整掌握后端鉴权、吊销与缓存一致性权衡 | 用 Redis + `go-redis/v9` 实现带防穿透与安全鉴权的完整缓存层 |

> **Stage 2 阶段实战**：完成项目二 `projects/02-flashflow/v1-monolith`（模块化单体），并用 `GoPulse` 进行高并发压测，输出《V1 压测崩溃与瓶颈诊断报告》（亲眼见证超卖、连接池耗尽与 RT 飙升）。

---

## Stage 3：分布式架构、高并发治理与可观测性（`docs/03-distributed-arch/`）

| 文档文件 | 核心知识点 | 零基础铺垫 / 心智锚点 | 动手验证 / 检验标准 |
| :--- | :--- | :--- | :--- |
| `01-mq-from-zero-with-redpanda.md` | **消息队列零基础精讲**：为什么同步调用扛不住流量？MQ 三大核心价值（削峰、解耦、异步）；Kafka/Redpanda 核心模型（Producer、Broker、Topic、Partition、Offset、Consumer Group）；消息可靠性（At-least-once）、**消费者幂等性设计**、死信队列（DLQ）；`twmb/franz-go` 实战 + Redpanda Console 可视化观察 | 从“前端按钮狂点 → 后端排队叫号机”的直白比喻切入，零前置术语直接讲透分布式日志队列 | 启动本机 Redpanda，写生产者/消费者组，故意 kill 一个消费者观察 Rebalance 与 Offset 变化，验证幂等去重 |
| `02-distributed-consistency-and-locks.md` | 为什么分布式环境下没有免费的“跨库 ACID”？**Redis + Lua 原子脚本**解决秒杀超卖、分布式锁原理与坑（超时续期、误删他人锁）、**Transactional Outbox（本地消息表）模式**解决“写 DB + 发 MQ 双写不一致”、最终一致性与 Saga 补偿思维 | 解释“为什么 `if stock > 0 { decr }` 在并发下必然超卖”与“发完 MQ 后 DB 事务回滚怎么办” | 跑通 Lua 原子扣减 + Outbox 后台投递实验，并发压测验证零超卖、零丢单 |
| `03-grpc-and-service-boundaries.md` | 什么时候该从单体拆出服务（**不拆微服务的理由比拆更重要**）、Protobuf 强契约与向后兼容演化规则、gRPC（Unary/Streaming、Interceptor 拦截器、Metadata、Context 超时链路传递）、HTTP vs gRPC 选型矩阵 | 对比前端 OpenAPI/JSON vs 内部服务 Protobuf/HTTP2 二进制契约 | 将 FlashFlow 库存模块抽离为独立 gRPC 服务，跑通超时级联取消 |
| `04-resilience-and-observability.md` | 稳定性工程：令牌桶/滑动窗口限流（单机 vs Redis 分布式）、熔断器（Circuit Breaker 三态）、`singleflight` 防缓存击穿、指数退避+抖动重试（Backoff + Jitter）、`errgroup` 并发扇出聚合降串行耗时；**可观测性三位一体**：OpenTelemetry 埋点、Prometheus 指标设计（RED/USE 方法）、Grafana 面板与 Jaeger 分布式 Trace 排障；**沉淀《接口变慢 10 分钟系统排障决策树（SOP）》**（压测复现 → Jaeger 定层 → Go `pprof` / DB `EXPLAIN (ANALYZE, BUFFERS)` 与锁等待视图 → 量化验证） | 教学员彻底告别“线上慢了只能猜”，建立覆盖应用层、数据库层、缓存层与下游依赖的证据化排障闭环 | 启动可观测性栈，在 Grafana 看到压测曲线，按 10 分钟 SOP 用 Jaeger + `pg_stat_statements` 精准定位一次人为注入的慢查询跨度 |

> **Stage 3 里程碑项目**：完成项目二 `projects/02-flashflow/v2-distributed`（V2 高并发分布式演进版），并与 V1 进行同硬件压测量化对比。

---

## Stage 4：AI 时代全栈架构师实战（`docs/04-ai-era-architecture/`）

| 文档文件 | 核心知识点 | 架构权衡与 AI 时代视角 | 动手验证 / 检验标准 |
| :--- | :--- | :--- | :--- |
| `01-gorm-in-production-and-orm-vs-sqlc.md` | **GORM 生产级架构指南**：隔离 ORM 模型与领域模型、事务 Context 传递、避坑清单（N+1 查询、零值字段更新丢失、隐式 Preload、Hook 副作用）；**深度架构复盘 ADR：`pgx+sqlc` vs `GORM`** | 结合项目二经验，建立“按业务复杂度与团队规模选数据层”的架构判断力 | 在同一数据库模型下对比两种写法生成的 SQL 与性能基准，写出选型 ADR |
| `02-task-queue-vs-event-stream.md` | 轻量级异步作业队列（基于 Redis 的 `asynq` / Redis Streams）原理与实战：重试策略、优先级队列、定时任务、并发控制；**深度架构复盘 ADR：什么时候用 Redpanda/Kafka，什么时候用 Redis 任务队列？** | 打破“只会一种 MQ”的局限，掌握事件流（日志、多订阅、顺序）与作业队列（单消费、延迟、状态追踪）的边界 | 实现异步文档处理 Worker，并与项目二 Redpanda 架构完成决策对照 |
| `03-llm-gateway-and-streaming-architecture.md` | 为什么 AI 应用需要独立的 LLM Gateway？OpenAI 兼容协议代理设计、**SSE（Server-Sent Events）流式转发与 `http.Flusher` 背压控制**、客户端断连时的 Context 取消止损、多上游模型路由与自动降级（Fallback）、**基于 Redis 的 RPM + TPM（Token 级）分布式限流**与流式结束后的异步精准计费 | 前端工程师熟悉前端 `EventSource`/`ReadableStream`，这里打通服务端流式代理、Chunk 解析与成本管控全链路 | 用内置 Mock LLM Server 跑通流式代理、上游 429 自动切换备用通道、中途断连即时止损 |
| `04-rag-pgvector-and-agent-workflows.md` | 企业级 RAG 后端流水线：文档异步解析与分块策略（Chunking）、Embedding 向量化、**PostgreSQL + `pgvector` HNSW 索引与混合检索（向量 + 全文检索 RRF 融合）**；Agent 编排后端核心：Tool Calling 执行契约、超时与步数熔断、**长耗时任务异步状态机（Pending → Running → Completed/Failed）** | 跳出“调一下 Python LangChain 脚本”的玩具思维，用 Go 打造高并发、可观测、可恢复的生产级 AI 引擎 | 在本机 `pgvector` 上跑通知识库入库 + 混合召回 + 多步 Tool Calling 状态机执行 |
| `05-architect-mindset-and-ai-code-governance.md` | 架构师核心元能力：Back-of-the-Envelope **容量估算**（QPS/内存/存储/带宽/Token 成本）、写好 ADR、系统演进与拆分红线；**AI 时代架构师工作法**：如何给 AI 写架构约束（Spec-Driven）、如何 5 分钟审出 AI 生成 Go 代码的致命并发/资源/事务隐患 | 提炼贯穿全课程的架构师心法，完成从“写代码的人”到“为系统结果负责的人”的蜕变 | 完成一份真实业务场景的容量估算 + 架构设计方案 + AI 代码 Review 实战 |

> **Stage 4 里程碑项目**：`projects/03-aethergate`（生产级 AI 网关 + 企业级 RAG + Agent 异步工作流 Go 后端底座）

---

## 专项实战、术语红线速查与自测题库（`docs/99-labs-and-reviews/`）

- `00-glossary-and-ai-guardrails.md`：**《全阶段架构词汇表 & 可直接喂给 AI 的红线约束速查手册》**（随 Stage 1 / Stage 2 / Stage 3 / Stage 4 逐阶段增量追加，沉淀每阶段解锁的核心架构术语、边界口诀及可直接复制给 AI 的 Prompt 红线条款）。
- `01-troubleshooting-labs.md`：7 个高仿真线上故障排查实验室（Goroutine 泄漏、连接池枯竭、**百万级大表慢接口专项诊断：深分页/缺失覆盖索引/N+1/`pg_stat_statements` 调优**、慢 SQL 死锁、缓存雪崩、MQ 堆积与重复消费、SSE 断连泄漏），附完整 10 分钟排障 SOP 与工具命令。
- `02-ai-generated-go-code-reviews.md`：12 道**“AI 代码审计题”**——每道给出一段“看似干净且能通过基础测试，但上线必炸”的 AI 风格 Go 代码，训练学员精准定位并发、内存、事务、大表查询、安全缺陷。
- `03-senior-architect-self-assessment.md`：从 Go 语言内核到分布式、慢接口系统优化、AI 架构的系统设计综合题库与架构师评分维度（含参考设计权衡思路）。
