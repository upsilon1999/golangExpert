# golangExpert：从零基础 Go 到 AI 时代全栈资深架构师

> 专为拥有 **3 年前端（JavaScript / TypeScript / Python）背景**、**Go 零基础、消息队列零基础、渴望补齐后端与分布式内功**、在 AI 时代建立不可替代架构壁垒的工程师打造的系统化自学课程与完整工程项目集。

---

## 为什么做这套体系？

市面上绝大多数 Go 教程存在两个极端：
- **太浅**：从 `for` 循环讲到写一个增删改查 Demo，学完依然不懂并发、不懂事务、不懂高可用，代码一上线就泄漏、死锁、超卖。
- **太跳**：一上来就堆砌 K8s 和十几个微服务，没有前置铺垫，前端转全栈的同学根本看不懂“为什么要这么拆”。

`golangExpert` 采用 **TS/Python 心智迁移 + 底层原理图解 + 演进式真实项目 + 故障排查实验室 + AI 代码审计** 五位一体路线，全仓包含 **37 篇主线自学教材 + 7 篇综合排障/审计/自测/彩排专著 + 17 个配套可运行实验/验证套件 + 3 个工业级递进项目（共 21 个独立 Go 模块） + 本机 Docker 基础设施底座**，让你在 **本机 Windows + Docker（32GB 内存友好）** 环境中，不靠到处零散搜索，就能独立跑通工业级后端与 AI 基础设施架构。

> **第一次打开本仓库？按这 3 步立刻开跑**：
> 1. 先运行下方 **30 秒快速上手检查**，确认 Go 环境可跑通首个实验；
> 2. 直接点击进入第 1 课：[Stage 0.1 — Windows 开发环境与 Go 工具链全配置](./docs/00-onboarding/01-dev-environment-setup.md)（若已装好 Go，可顺手跳到 [Stage 0.2 — TS/Python 速通映射](./docs/00-onboarding/02-ts-python-to-go-bridge.md)）；
> 3. 顺着下方导航地图从 `Stage 1` 逐篇往下学；途中遇到任何陌生后端/分布式术语，随时打开 [00 — 全阶段架构术语与 AI 红线速查手册](./docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md) 查白话解释。

---

## ⚡ Windows PowerShell 30 秒快速上手检查

> **零焦虑提示**：**Stage 0 与 Stage 1（含项目一 `GoPulse`）完全零外部中间件依赖**，只需要安装 Go 1.23+ 即可立刻开跑；Docker Desktop 等学到 **Stage 2** 再启动也不迟。

打开 **Windows PowerShell**（在仓库根目录执行，以下命令 100% 兼容 PowerShell 5.1，不使用 `&&`）：

```powershell
# 1. 检查 Go 版本（要求 Go 1.23+）
go version

# 2. 检查 Docker Desktop 状态（Stage 2 起需要；若 Stage 0–1 未启动 Docker 导致 docker info 报错，直接忽略即可）
docker --version
docker info --format "Docker Engine {{.ServerVersion}} | CPUs={{.NCPU}}"

# 3. 一键运行第 1 个零依赖实验（Mini-Lab 0：语法、defer、内存对齐与指针接收者）
Push-Location docs\01-go-internals\labs\lab00-syntax-basics  # 切入首个实验目录
go run .
go test -race -count=1 ./...                                # -count=1 跳过测试缓存，确保每次真实执行
Pop-Location                                                # 返回仓库根目录
```

**看到类似输出，说明你的本机 Go 开发与竞态检测环境已经完全就绪**：

```text
=== 1. [00a] iota 权限位掩码与 strconv ===
uid=1001 初始权限=0011 可写=true
...
=== 3. [01] Struct 内存对齐与值/指针接收者 ===
BadLayout  sizeof=24 bytes (offsets: Paid=0, OrderID=8, Active=16)
GoodLayout sizeof=16 bytes (offsets: OrderID=0, Paid=8, Active=9)
ok  	example.com/lab00-syntax-basics	...
```

> **Windows 高频小排坑**：
> - 如果 `go test -race ./...` 提示 `cgo: C compiler "gcc" not found`，说明本机尚未安装 GCC（Go 的 `-race` 数据竞态检测器依赖 CGO）。你可以先跑 `go test ./...`（或下方一键脚本加 `-SkipRace`）验证代码，然后直接点击下方 **Stage 0 第 1 课**按步骤 3 分钟装好 MinGW/TDM-GCC。
> - Windows PowerShell 5.1 中 `curl` 默认是 `Invoke-WebRequest` 的别名，全仓文档中所有 HTTP 调试命令均统一使用 **`curl.exe`** 或原生 PowerShell 命令，直接复制即可运行。

### 🛡️ 一键回归验收脚本（`scripts/verify-all.ps1`）与 CI 门禁

当你修改了任意实验/项目代码，或想一次性体检本机环境与全仓 21 个 Go 模块（17 个阶段实验套件 + 4 个核心项目模块）时，可以直接在仓库根目录运行 [scripts/verify-all.ps1](./scripts/verify-all.ps1)（兼容 Windows PowerShell 5.1+）：

```powershell
# 1. 全仓 21 个 Go 模块完整回归（go vet + go test -race -count=1 + 全仓 Markdown 相对链接断链检测）
.\scripts\verify-all.ps1

# 2. 按路径关键字快速回归单个模块（大小写不敏感，例如只测 aethergate 或 lab03）
.\scripts\verify-all.ps1 -Filter aethergate
.\scripts\verify-all.ps1 -Filter lab03 -SkipMarkdown

# 3. 本机尚未安装 GCC/CGO 时，跳过 -race 仅跑普通单测与静态检查
.\scripts\verify-all.ps1 -SkipRace
```

> **持续集成（CI）同步守门**：仓库根目录已内置 GitHub Actions 流水线 [.github/workflows/ci.yml](./.github/workflows/ci.yml)，每次 `push` / `pull_request` 均会自动在 `ubuntu-latest` 上对全部 21 个 Go 模块执行 `go vet ./...`、`go test -race -count=1 ./...` 与全仓 Markdown 断链扫描，确保教材与代码长期处于 `0` 断链、`100% PASS` 状态。

---

## 🗺️ 学习全景地图（L1 → L4 能力跃迁）

```mermaid
flowchart TD
    S0["Stage 0：环境底座与 TS/Python → Go 思维桥<br/>零外部依赖"] --> S1["Stage 1：Go 语言本质、并发内核与 pprof 调优<br/>5 个 Mini-Labs + 项目一 GoPulse（纯标准库）"]
    S1 --> INF["infra/ 本机 Docker 底座<br/>PostgreSQL(pgvector) + Redis + Redpanda + OTel/Prom/Grafana/Jaeger"]
    INF --> S2["Stage 2：现代 Go 后端工程化与数据底座<br/>net/http → Gin、pgx+sqlc、MVCC/行锁、百万大表索引、Redis/JWT<br/>+ 项目二 FlashFlow V1（单体压测打爆）"]
    S2 --> S3["Stage 3：分布式架构、高并发治理与可观测性<br/>零基础 Redpanda MQ、Lua/Outbox 一致性、gRPC、限流熔断、10 分钟排障 SOP<br/>+ 项目二 FlashFlow V2（分布式演进与量化对比）"]
    S3 --> S4["Stage 4：AI 时代全栈架构师实战<br/>GORM vs sqlc、任务队列 vs 事件流、LLM Gateway/SSE/TPM、pgvector RAG、Agent 状态机<br/>+ 项目三 AetherGate（AI 底座 + 内置 Mock LLM）"]
    S4 --> REV["99-labs-and-reviews 毕业验收<br/>全阶段术语红线 + 7 大故障排障 + 12 道 AI 代码审计 + L1–L4 架构师自测"]
```

---

## 🚀 零基础从第 1 课开跑：全课程直达学习导航地图

> **使用方式**：按从上到下的编号顺序学习即可。每一篇文档自带“TS/Python 心智对照 + 原理 Mermaid 图 + 可运行示例 + AI 踩坑哨兵 + 思考题参考思路”；遇到不熟的后端/分布式术语，随时打开 [《全阶段架构术语与 AI 红线速查手册》](./docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md) 对照。

### Stage 0：环境搭建与思维切换（零 Docker 依赖，预计 0.5 天）

| 序号 | 教材直达入口 | 核心突破与你将完成什么 |
| :---: | :--- | :--- |
| **0.1** | [01 — Windows 开发环境与 Go 工具链全配置](./docs/00-onboarding/01-dev-environment-setup.md) | 装好 Go 1.23+、VS Code + `gopls`/Delve 断点调试、GCC(`-race`)、`golangci-lint` 与 Docker Desktop 内存配额 |
| **0.2** | [02 — TS / Python 工程师 Go 速通映射指南](./docs/00-onboarding/02-ts-python-to-go-bridge.md) | 三栏对照抹平“无 `class`/无 `try-catch`/零值/包可见性”思维落差，避开转型前两周必踩的 10 个坑 |

---

### Stage 1：Go 语言本质、并发编程与运行时内核（零 Docker 依赖，预计 2~3 周）

#### 1A：语法基石、内存模型、复合类型、接口泛型与错误处理

| 序号 | 教材 / 实验直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **1.1** | [00a — 程序结构、变量常量、类型与控制流](./docs/01-go-internals/00a-syntax-basics-types-and-control-flow.md) | 包与 `init()`、`var`/`:=`/零值、`iota` 位掩码、显式类型转换、`for range`（Go 1.22 语义） |
| **1.2** | [00b — 函数、闭包、defer、数组与结构体](./docs/01-go-internals/00b-functions-closures-defer-and-structs.md) | 多返回值、闭包捕获、`defer` 栈序与求值时机、Struct Tag 与 JSON 序列化 |
| **1.3** | [01 — 内存模型、值语义、指针、结构体对齐与方法接收者](./docs/01-go-internals/01-memory-values-pointers.md) | 打破“对象默认传引用”直觉；实测 Struct 内存对齐（`24B → 16B`）；值/指针接收者选择铁律 |
| **🧪 Lab 0** | [Mini-Lab 0：语法基石与内存/指针验证实验](./docs/01-go-internals/labs/lab00-syntax-basics/README.md) | 跑通 `00a`、`00b`、`01` 全部实操用例与 `-race` 测试 |
| **1.4** | [02a — Slice 底层原理与共享数组污染](./docs/01-go-internals/02a-slice-internals.md) | 三元组（`ptr/len/cap`）、扩容机制、共享底层数组污染与 `s[a:b:c]` 防护、`nil` vs 空切片 |
| **1.5** | [02b — Map、String 与 UTF-8 底层机制](./docs/01-go-internals/02b-map-string-utf8-internals.md) | Map 随机遍历与并发写 Fatal Panic、`string`/`[]byte`/`rune` UTF-8 坑、`strings.Builder` |
| **1.6** | [03a — 结构体组合与隐式接口](./docs/01-go-internals/03a-composition-and-interfaces.md) | 组合优于继承、消费方小接口、类型断言、`iface/eface` 与著名的 **`nil` 接口陷阱** |
| **1.7** | [03b — Go 泛型与工程克制实践](./docs/01-go-internals/03b-generics-and-practical-patterns.md) | 类型约束（`comparable`/`~T`）、泛型 vs Interface 选型边界（拒绝过度类型体操） |
| **1.8** | [04 — Go 错误处理哲学与 `panic/recover` 边界](./docs/01-go-internals/04-error-handling-philosophy.md) | Sentinel Error、`%w` 错误链、`errors.Is`/`As`/`Join`、严禁用 `panic` 做业务报错 |
| **🧪 Lab 1** | [Mini-Lab 1：Slice/Map/Interface 与错误链综合实验](./docs/01-go-internals/labs/lab01-slice-map-interface/README.md) | 亲手复现 Slice 共享污染、Map 并发崩、nil 接口陷阱并用小接口重构 |

#### 1B：并发编程核心（彻底打破 JS 单线程 Event Loop 惯性）

| 序号 | 教材 / 实验直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **1.9** | [05 — 进程/线程/协程扫盲与 Go GMP 调度器](./docs/01-go-internals/05-goroutine-and-gmp-scheduler.md) | 对比 JS Event Loop vs Go M:N 多核抢占调度、Work Stealing、栈动态扩缩容 |
| **1.10** | [06a — Channel 通信基础与 `select` 多路复用](./docs/01-go-internals/06a-channel-basics-and-select.md) | 无缓冲 vs 有缓冲阻塞规则、死锁复现、谁写谁关原则、`select` 超时控制 |
| **1.11** | [06b — 四大工程并发模式与 Worker Pool](./docs/01-go-internals/06b-concurrency-patterns-and-worker-pool.md) | Worker Pool 背压限流、Pipeline、Fan-in/Fan-out、Or-Done 与优雅收敛 |
| **🧪 Lab 2** | [Mini-Lab 2：手写带背压与错误聚合的 Worker Pool](./docs/01-go-internals/labs/lab02-worker-pool/README.md) | 实战并发限流池并压测验证背压生效 |
| **1.12** | [07 — 共享内存竞态、`sync` 原语与内存模型](./docs/01-go-internals/07-sync-primitives-and-memory-model.md) | 多核 Data Race 本质、`Mutex`/`RWMutex`/`WaitGroup`/`Once`/`Pool`/`atomic`/`errgroup` |
| **1.13** | [08 — `context.Context` 树形取消与生命周期治理](./docs/01-go-internals/08-context-propagation-and-lifecycle.md) | 类比 `AbortController` 扩展到全调用树、`WithTimeout`/`WithCancel` 与防 Goroutine 泄漏黄金法则 |
| **🧪 Lab 3** | [Mini-Lab 3：并发安全 LRU Cache 与泄漏排查实验](./docs/01-go-internals/labs/lab03-concurrent-lru/README.md) | 用 `go test -race` 抓出竞态 Bug 并验证取消后零 Goroutine 泄漏 |

#### 1C：测试体系、内存逃逸、GC 与 `pprof` 排障 + 里程碑项目一

| 序号 | 教材 / 实验 / 项目直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **1.14** | [09 — 表格驱动测试、Benchmark 与 Fuzz 模糊测试](./docs/01-go-internals/09-testing-benchmark-fuzzing.md) | Table-Driven Tests、`httptest`、`b.ReportAllocs()` 与 Fuzzing |
| **1.15** | [10a — 栈与堆、逃逸分析与三色标记 GC](./docs/01-go-internals/10a-escape-analysis-and-gc.md) | 用 `-gcflags="-m"` 亲眼定位逃逸原因，理解三色并发标记与写屏障 |
| **1.16** | [10b — `pprof` 与 `go tool trace` 全流程排障](./docs/01-go-internals/10b-pprof-and-trace-troubleshooting.md) | CPU/Heap/Goroutine/Mutex 剖析与火焰图解读 |
| **🧪 Lab 4** | [Mini-Lab 4：`pprof` 埋雷慢接口十倍性能优化实验](./docs/01-go-internals/labs/lab04-pprof-troubleshooting/README.md) | 亲手抓出 CPU 热点、内存暴涨与协程泄漏并量化验证优化效果 |
| **🏆 项目一** | [**`01-gopulse`：高并发 HTTP 压测与健康巡检引擎**](./projects/01-gopulse/README.md)<br/>配套：[架构详解](./projects/01-gopulse/docs/architecture.md) · [ADR-001 连接池与对象复用权衡](./projects/01-gopulse/docs/adr/001-transport-and-pool-tuning.md) | **Stage 1 结业验收**：纯 Go 标准库零依赖实现压测 CLI（后续 Stage 2–3 将直接拿它压垮 `FlashFlow V1`！） |

---

### 🐳 本地基础设施底座：Docker Compose 分层环境（Stage 2 起启用）

| 入口 | 配套文件 | 说明 |
| :--- | :--- | :--- |
| [**`infra/` 本机 Docker 底座与零基础启停指南**](./infra/README.md) | [docker-compose.yml](./infra/docker-compose.yml) · [verify-infra.ps1](./infra/scripts/verify-infra.ps1) · [端口与内存设计规范](./docs/design/03-infra-and-docker-design.md) | 支持 `--profile core`（PostgreSQL 16 + `pgvector` + Redis 7）、`mq`（Redpanda + Console）、`observability`（OTel/Prom/Grafana/Jaeger）及 `all` 一键启停，全开上限仅 ~5.3GB |

---

### Stage 2：现代 Go 后端工程化与数据底座（需开启 `--profile core`，预计 2~3 周）

| 序号 | 教材 / 实验 / 项目直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **2.1** | [01 — `net/http` 底层原理、连接池陷阱与优雅停机](./docs/02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md) | 一连接一 Goroutine、Go 1.22 `ServeMux`、洋葱中间件、`resp.Body` 泄漏坑、OS 信号优雅停机 |
| **🧪 Lab 1** | [Lab 1：纯标准库生产级 HTTP 服务实战](./docs/02-backend-engineering/labs/lab01-stdlib-http-server/README.md) | 零框架手写带超时、恢复、日志、优雅停机的 REST 服务 |
| **2.2** | [02 — Gin 生产架构、Clean Architecture 与手动 DI](./docs/02-backend-engineering/02-gin-production-architecture.md) | Radix Tree 路由、统一错误映射、`log/slog` 结构化日志、Handler→Service→Repo 清晰分层 |
| **🧪 Lab 1b** | [Lab 1b：Gin 分层架构与可测试依赖注入](./docs/02-backend-engineering/labs/lab01b-gin-clean-arch/README.md) | 验证领域层零框架耦合与 Mock 单元测试 |
| **2.3** | [03a — PostgreSQL 工程起步与 `pgx/v5 + sqlc`](./docs/02-backend-engineering/03a-postgresql-basics-and-pgx-sqlc.md) | `pgxpool` 连接池调优、Schema 迁移、`sqlc` SQL-First 编译期强类型代码生成 |
| **2.4** | [03b — PostgreSQL 事务、MVCC 快照、行锁与死锁](./docs/02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) | 零数据库基础图解 MVCC、隔离级别、`SELECT ... FOR UPDATE` 行锁与乐观锁 |
| **🧪 Lab 2** | [Lab 2：并发扣款超卖、行锁死锁与 `sqlc` 实战](./docs/02-backend-engineering/labs/lab02-pg-lock-and-sqlc/README.md) | 亲眼复现无锁超卖与死锁，并用行锁/乐观锁修复 |
| **2.5** | [03c — PostgreSQL 百万级大表索引与慢查询调优专项](./docs/02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) | B-Tree、最左前缀、回表与覆盖索引 `INCLUDE`、`EXPLAIN (ANALYZE, BUFFERS)`、游标分页、`pg_stat_statements` |
| **2.6** | [04a — Redis 底层机制与缓存架构模式](./docs/02-backend-engineering/04a-redis-internals-and-caching-patterns.md) | 单线程事件循环、Cache-Aside、**缓存穿透/击穿/雪崩**防御、`go-redis/v9` 生产实践 |
| **🧪 Lab 3** | [Lab 3：百万行大表千倍提速 + Redis 缓存攻防](./docs/02-backend-engineering/labs/lab03-pg-million-rows-and-redis/README.md) | 灌入 100 万行数据实测 `Seq Scan → Index Only Scan`，并实战 Redis 防穿透/防击穿 |
| **2.7** | [04b — JWT 双令牌、RBAC 权限与 Web 安全防线](./docs/02-backend-engineering/04b-jwt-rbac-and-web-security.md) | Access/Refresh Token 吊销与轮换、RBAC 中间件、密码哈希、防 SQL 注入/CORS/限流 |
| **🏆 项目二 V1** | [**`02-flashflow` 总览**](./projects/02-flashflow/README.md) · [**V1 模块化单体实战**](./projects/02-flashflow/v1-monolith/README.md)<br/>配套：[V1 架构文档](./projects/02-flashflow/docs/v1-architecture.md) · [V1 压测打爆瓶颈复盘](./projects/02-flashflow/docs/v1-loadtest-postmortem.md) · [ADR-001](./projects/02-flashflow/docs/adr/001-modular-monolith-first.md) · [ADR-002](./projects/02-flashflow/docs/adr/002-pgx-sqlc-over-orm.md) | **Stage 2 结业验收**：先写出干净单体（`:8081`），再用 `GoPulse` 压测暴露行锁争抢与连接池耗尽，为 Stage 3 演进建立量化动机 |

---

### Stage 3：分布式架构、高并发治理与可观测性（需开启 `--profile all`，预计 3~4 周）

| 序号 | 教材 / 实验 / 项目直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **3.1** | [01a — 消息队列零基础精讲与 Redpanda 架构](./docs/03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) | 从“为什么需要 MQ”零起点讲透 Topic/Partition/Offset/Consumer Group + Console (`:8085`) 可视化观察 |
| **3.2** | [01b — MQ 可靠性、消费者幂等、DLQ 与 `franz-go`](./docs/03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md) | At-least-once、局部顺序性、幂等去重表、重试与死信队列（DLQ）、`twmb/franz-go` 生产写法 |
| **🧪 Lab 1** | [Lab 1：Redpanda 从零到一与 Rebalance/幂等实测](./docs/03-distributed-arch/labs/lab01-redpanda-zero-to-one/README.md) | 故意 kill 消费者亲眼观察 Rebalance、Consumer Lag 与幂等防重 |
| **3.3** | [02 — 分布式一致性、Redis Lua 原子脚本与 Outbox 模式](./docs/03-distributed-arch/02-distributed-consistency-and-locks.md) | Lua 原子预扣库存防超卖、分布式锁坑点、**Transactional Outbox** 解决写 DB + 发 MQ 双写不一致 |
| **3.4** | [03 — gRPC、Protobuf 契约与服务拆分红线](./docs/03-distributed-arch/03-grpc-and-service-boundaries.md) | **何时不该拆微服务**、Protobuf 向后兼容、gRPC 拦截器与 Context 超时链路传递 |
| **🧪 Lab 2** | [Lab 2：Lua 原子扣减 + Outbox 投递 + gRPC 超时级联](./docs/03-distributed-arch/labs/lab02-outbox-and-grpc/README.md) | 并发验证零超卖、零丢单与 gRPC 超时取消传播 |
| **3.5** | [04a — 高可用稳定性工程（限流/熔断/退避/`singleflight`）](./docs/03-distributed-arch/04a-resilience-patterns.md) | 令牌桶/滑动窗口限流、熔断器三态机、`singleflight` 防击穿、退避抖动重试与并发扇出 |
| **3.6** | [04b — OpenTelemetry 可观测性与《接口变慢 10 分钟排障 SOP》](./docs/03-distributed-arch/04b-observability-and-troubleshooting-sop.md) | Metrics/Traces/Logs 三位一体、RED/USE 指标、Jaeger 火焰图与结构化慢接口定位决策树 |
| **🧪 Lab 3** | [Lab 3：稳定性组件与 OTel 全链路排障演练](./docs/03-distributed-arch/labs/lab03-resilience-and-observability/README.md) | 实测熔断降级、`singleflight` 合并回源并按 10 分钟 SOP 抓出慢 Span |
| **🏆 项目二 V2** | [**`02-flashflow` V2 高并发分布式演进版**](./projects/02-flashflow/v2-distributed/README.md)<br/>配套：[V2 架构文档](./projects/02-flashflow/docs/v2-architecture.md) · [V1 vs V2 同机压测对比](./projects/02-flashflow/docs/v1-vs-v2-benchmark.md) · [ADR-003 Outbox](./projects/02-flashflow/docs/adr/003-transactional-outbox.md) · [ADR-004 gRPC 拆分](./projects/02-flashflow/docs/adr/004-grpc-inventory-split.md) | **Stage 3 结业验收**：Redis Lua + Outbox + Redpanda + gRPC 库存服务（`:8082`/`:9091`）+ Grafana/Jaeger，同机量化验证演进收益 |

---

### Stage 4：AI 时代全栈资深架构师实战（需开启 `--profile core` 或 `all`，预计 3~4 周）

| 序号 | 教材 / 实验 / 项目直达入口 | 核心知识点与动手闭环 |
| :---: | :--- | :--- |
| **4.1** | [01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度对比](./docs/04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md) | 隔离 ORM 与领域层、规避 N+1 / 零值更新 / Hook 失控、建立数据层选型 ADR 判断力 |
| **4.2** | [02 — 轻量异步任务队列（Redis）vs 事件流（Redpanda/Kafka）](./docs/04-ai-era-architecture/02-task-queue-vs-event-stream.md) | 作业队列重试/优先级/并发控制，彻底分清“何时用 Redis 队列，何时用 Kafka” |
| **🧪 Lab 1** | [Lab 1：GORM 避坑对照 + 轻量异步任务队列实战](./docs/04-ai-era-architecture/labs/lab01-gorm-and-task-queue/README.md) | 实测 GORM 零值/N+1 陷阱并跑通异步任务消费与失败重试 |
| **4.3** | [03 — LLM Gateway 流式背压、Fallback 与 Token 限流计费](./docs/04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) | OpenAI 兼容代理、SSE `http.Flusher` 背压、客户端断连实时止损、Redis RPM+TPM 限流与异步计费 |
| **4.4** | [04a — 企业级 RAG 流水线与 `pgvector` 混合检索（RRF）](./docs/04-ai-era-architecture/04a-rag-and-pgvector-hybrid-search.md) | Embedding 直觉、文档切片、PostgreSQL `pgvector` HNSW + `tsvector` 全文检索 RRF 融合排序 |
| **🧪 Lab 2** | [Lab 2：SSE 断连止损网关与 RRF 混合检索实战](./docs/04-ai-era-architecture/labs/lab02-llm-gateway-and-rag/README.md) | 实测 SSE 流式转发断连即时省 Token 与 RRF 混合召回打分 |
| **4.5** | [04b — Agent 持久化异步状态机编排引擎](./docs/04-ai-era-architecture/04b-agent-workflows-and-state-machine.md) | Tool Calling 契约、ReAct 循环、步数/超时/Token 预算熔断、状态机持久化与断点恢复 |
| **4.6** | [05 — AI 时代架构师元能力：容量估算、ADR 与 AI 代码治理](./docs/04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md) | Back-of-the-Envelope 容量估算、Spec-Driven 约束 AI 写码、5 分钟审出 AI 致命并发/事务隐患 |
| **🧪 Lab 3** | [Lab 3：Agent 状态机熔断 + 系统容量估算验证](./docs/04-ai-era-architecture/labs/lab03-agent-state-machine-and-capacity/README.md) | 跑通多步工具调用状态机熔断与容量估算模型校验 |
| **🏆 项目三** | [**`03-aethergate`：LLM 网关 + 企业级 RAG + Agent 异步后端**](./projects/03-aethergate/README.md)<br/>配套：[系统架构详解](./projects/03-aethergate/docs/architecture.md) · [ADR-001 GORM vs sqlc](./projects/03-aethergate/docs/adr/001-gorm-vs-sqlc-retrospective.md) · [ADR-002 任务队列 vs Kafka](./projects/03-aethergate/docs/adr/002-redis-task-queue-vs-redpanda.md) · [ADR-003 pgvector 混合 RAG](./projects/03-aethergate/docs/adr/003-pgvector-hybrid-rag.md) | **Stage 4 旗舰毕业项目**：内置 Mock LLM（`:8084`）零 API 成本全链路运行（`:8083`），配置环境变量可无缝切换真实 OpenAI / 本地 Ollama |

---

### 🧰 贯穿全阶段的伴学工具箱与毕业验收（`docs/99-labs-and-reviews/`）

| 伴学资源 | 配套可运行套件 | 什么时候打开它最有效？ |
| :--- | :--- | :--- |
| [00 — 全阶段架构术语与 AI 红线速查手册（V1.0）](./docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md) | — | **全程随时翻阅**：速查 Stage 1–4 全部底层术语白话定义 + 可直接复制喂给 AI 助手的 Go 架构红线 Prompt |
| [01 — 7 大高仿真线上故障排查实验室](./docs/99-labs-and-reviews/01-troubleshooting-labs.md)<br/>[01a — 百万级大表慢接口深度解剖专项](./docs/99-labs-and-reviews/01a-million-row-slow-api-deep-dive.md) | [troubleshooting-suite 可运行验证套件](./docs/99-labs-and-reviews/labs/troubleshooting-suite/README.md) | **每学完一个 Stage 后立刻演练对应故障**（Goroutine 泄漏、连接池枯竭、百万行慢 SQL、死锁、缓存雪崩、MQ 重复消费、SSE 断连泄漏） |
| [02 — AI 生成 Go 代码审计题（上：并发/内存/数据库）](./docs/99-labs-and-reviews/02-ai-generated-go-code-reviews.md)<br/>[02b — AI 生成 Go 代码审计题（下：安全/分布式/AI 网关）](./docs/99-labs-and-reviews/02b-ai-code-reviews-security-distributed-ai.md) | [ai-code-review-suite 零依赖验证套件](./docs/99-labs-and-reviews/labs/ai-code-review-suite/README.md) | **Stage 2 / Stage 4 后重点刷题**：12 道“看似干净能跑、上线必炸”的 AI 代码审题与 `-race` 复现验证 |
| [03 — 资深架构师系统设计综合自测题库（L1–L4 评估）](./docs/99-labs-and-reviews/03-senior-architect-self-assessment.md) | — | **全课程结业自检**：6 道架构师级系统设计大题 + L1–L4 能力雷达自评矩阵 |
| [04 — V1.0 全栈真机 Docker 端到端彩排手册](./docs/99-labs-and-reviews/04-v1-release-e2e-playbook.md) | [`infra/scripts/verify-infra.ps1`](./infra/scripts/verify-infra.ps1) · [`scripts/verify-all.ps1`](./scripts/verify-all.ps1) | **V1.0 终极真机演练**：一页串联 8 容器健康检查、百万行 SQL 千倍加速、`FlashFlow` V1→V2 同机压测对比、`AetherGate` 全链路 + Grafana 大屏与本地 Ollama/OpenAI 零代码切换 |

---

## 三大递进式完整项目速览

| 项目 | 对应阶段 | 本机监听端口 | 核心技术栈 | 核心架构训练目标 |
| :--- | :---: | :---: | :--- | :--- |
| [**`01-gopulse`**](./projects/01-gopulse/README.md)<br/>高并发压测与巡检引擎 | Stage 1 | `6060` (可选 pprof) | 纯 Go 标准库（零数据库） | Worker Pool、Channel 流水线、Context 取消、`sync.Pool`、`-race` 竞态排查、`pprof` 调优 |
| [**`02-flashflow`**](./projects/02-flashflow/README.md)<br/>演进式秒杀与订单系统 | Stage 2–3 | V1: `8081`<br/>V2: `8082` / gRPC `9091` | Gin + `pgx/v5 + sqlc` + PostgreSQL + Redis + **Redpanda (Kafka)** + gRPC + OTel/Prom/Grafana/Jaeger | **先写 V1 单体再压垮它**，再演进到 V2：Redis+Lua 防超卖、MQ 削峰、Outbox 最终一致性、限流熔断与全链路观测 |
| [**`03-aethergate`**](./projects/03-aethergate/README.md)<br/>AI 网关 + RAG + Agent 后端 | Stage 4 | API: `8083`<br/>MockLLM: `8084`<br/>Worker: `8086` | Gin + **GORM** + `pgvector` + Redis + 轻量异步队列 + OpenAI 协议兼容 + 内置 Mock LLM | 多模型路由与 Fallback、SSE 流式透传与断连止损、TPM/RPM 限流计费、向量+全文混合检索、长任务状态机 |

---

## 仓库治理、设计与交付 Specs 索引

- **协作规范与质量红线**：[AGENTS.md](./AGENTS.md)
- **分阶段交付总进度看板**：[PROGRESS.md](./PROGRESS.md)
- **自动化回归脚本与 CI 门禁**：
  - [scripts/verify-all.ps1](./scripts/verify-all.ps1)（全仓 21 模块 `go vet` + `go test -race` + Markdown 断链一键回归，支持 `-Filter` / `-SkipRace` / `-SkipMarkdown`）
  - [.github/workflows/ci.yml](./.github/workflows/ci.yml)（GitHub Actions `push` / `pull_request` 自动化质量门禁）
- **顶层设计文档（单一真相源）**：
  - [00 — 总体架构与技术选型设计](./docs/design/00-master-architecture.md)
  - [01 — 全量自学课程大纲（Stage 0–4）](./docs/design/01-curriculum-syllabus.md)
  - [02 — 三大核心项目架构详细设计](./docs/design/02-projects-architecture.md)
  - [03 — 本机 Docker 基础设施与端口规划设计](./docs/design/03-infra-and-docker-design.md)
- **自学文档规范与阶段交付 Specs**：
  - [00 — 自学文档编写规范与三阶段自检验收标准](./specs/00-self-study-doc-spec.md)
  - [01 — M1 交付规格（Stage 0–1 + GoPulse）](./specs/01-stage-0-1-spec.md)
  - [02 — M2 交付规格（Infra + Stage 2–3 + FlashFlow）](./specs/02-stage-2-3-spec.md)
  - [03 — M3 交付规格（Stage 4 + AetherGate + 综合题库）](./specs/03-stage-4-spec.md)
  - [04 — M4 交付规格（V1.0 正式发版收口、全仓自动化回归与端到端彩排）](./specs/04-v1-release-polish-spec.md)

---

## 推荐本机环境

- **Go**：`1.23+`（建议最新稳定版）
- **Docker**：Docker Desktop（本机 32GB 内存，建议给 WSL2 / Docker 分配 `8GB` ~ `12GB` 内存上限，即可轻松运行全部 8 个中间件与可观测性容器）
- **IDE**：VS Code（配官方 Go 插件）或 GoLand
- **终端**：Windows PowerShell 5.1+ / Windows Terminal

---

## 自学建议（如何最大化吸收？）

1. **不要只看不敲**：全仓 17 个实验/验证套件均可一键运行，务必亲手跑通 `go test -race`、亲手用 `pprof` 抓一次泄漏、亲手把百万行 SQL 从秒级调到毫秒级。
2. **先想权衡，再看答案**：遇到架构思考题和 ADR（架构决策记录）时，先用 5 分钟写下自己的选择与理由，再展开参考分析，建立自己的 Trade-off 决策肌肉记忆。
3. **善用 AI，但守住架构底线**：可以让 AI 辅助生成样板代码，但**并发边界、Context 生命周期、事务与锁范围、资源关闭、指标基数控制**必须自己逐行过审——随时配合 [00 — 术语与 AI 红线速查手册](./docs/99-labs-and-reviews/00-glossary-and-ai-guardrails.md) 和 [AI 代码审计题库](./docs/99-labs-and-reviews/02-ai-generated-go-code-reviews.md) 反复训练。
