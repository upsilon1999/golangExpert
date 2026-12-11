# 00 — 全阶段架构术语速查表 & 可直接喂给 AI 的红线约束手册（终审定稿 V1.0）

> **定位**：本手册是贯穿 `golangExpert` 全课程（Stage 0–4 + 三大完整项目）的**架构师随身速查卡**与 **AI 编程护栏库**：
> - ✅ **Stage 0–1（已定稿）**：Go 工具链、语言内核、内存模型、并发调度、生命周期、测试、GC 与 `pprof` 调优（关联项目一 `GoPulse`）
> - ✅ **Stage 2（已定稿）**：`net/http`/Gin、Clean Architecture、PostgreSQL MVCC/行锁/百万级大表索引、Redis 缓存与安全鉴权（关联项目二 `FlashFlow V1`）
> - ✅ **Stage 3（已定稿）**：Redpanda/Kafka 消息队列、分布式一致性/Outbox、gRPC/Protobuf、高可用容错、OpenTelemetry 可观测性与慢接口 10 分钟排障 SOP（关联项目二 `FlashFlow V2`）
> - ✅ **Stage 4（已定稿）**：GORM vs `sqlc`、异步作业队列 vs 事件流、LLM Gateway 流控背压、RAG/`pgvector` RRF、Agent 持久化状态机与容量估算/AI 治理（关联项目三 `AetherGate`）
> - ✅ **全阶段终审定稿（V1.0 · 已于 `M3-T5a` 完成全量术语补齐、链接核验与 18 条合并版总控提示词整合）**

---

## 零、快速导航与终极一键复制区

### 0.1 按实战场景 3 秒反查导航

| 你当前遇到的问题 | 直达速查位置 | 配套实战排障 / 深入文档 |
| :--- | :--- | :--- |
| **准备让 AI 写新的 Go 后端模块** | [0.2 一键复制：全阶段 18 条 AI 红线总控 Prompt](#02-一键复制全阶段-18-条-ai-红线总控提示词stage-04-完整合集) | 分阶段细则：第 2 / 5 / 8 / 11 部分 |
| **Review AI 刚生成的 Go PR（5 分钟抓虫）** | 48 条闪电审查雷达：[#1–#12](#第三部分ai-生成-go-代码-5-分钟闪电审查清单stage-01-必查-12-项) · [#13–#24](#第六部分ai-生成-go-代码-5-分钟闪电审查清单stage-2-新增必查-13--24) · [#25–#36](#第九部分ai-生成-go-代码-5-分钟闪电审查清单stage-3-新增必查-25--36) · [#37–#48](#第十二部分ai-生成-go-代码-5-分钟闪电审查清单stage-4-新增必查-37--48) | [02 — 12 道 AI 代码审计题（上）](./02-ai-generated-go-code-reviews.md) · [02b（下）](./02b-ai-code-reviews-security-distributed-ai.md) |
| **线上接口变慢、Goroutine/内存暴涨、死锁或 MQ 堆积** | [0.3 线上排障与三大项目高频补充术语](#03-stage-0-与线上排障高频补充术语) + [4.2 PG 大表调优](#42-postgresql-工程化事务并发与百万级大表调优) + [7.3 可观测性与 SOP](#73-高可用容错治理与可观测性三位一体) | [01 — 7 大线上故障排查实验室](./01-troubleshooting-labs.md) · [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md) |
| **做技术选型与写 ADR（`sqlc` vs `GORM`、Redis 队列 vs Kafka）** | [第十三部分：三大项目架构与 ADR 决策索引](#第十三部分三大项目架构与-adr-决策索引全仓速查) | [05 — 架构师心法与容量估算](../04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md) |
| **真机一键彩排全部容器、百万行 SQL、FlashFlow 与 AetherGate** | [04 — V1.0 全栈真机 Docker 端到端彩排手册](./04-v1-release-e2e-playbook.md) | [`infra/` Docker 操作指南](../../infra/README.md) · [`scripts/verify-all.ps1`](../../scripts/verify-all.ps1) |

---

### 0.2 一键复制：全阶段 18 条 AI 红线总控提示词（Stage 0–4 完整合集）

> **使用方式**：开启任何 Go 1.23+ 生产后端（Web API / PostgreSQL / Redis / Kafka / gRPC / LLM Gateway / RAG / Agent）任务前，**直接复制下方这一整块**粘贴到项目的 `AGENTS.md`、`.cursorrules` 或对话系统提示词中，即可一次性激活全部 **18 条全栈 Go 架构红线**。

```markdown
### Go 1.23+ 全栈后端与 AI Native 架构工程红线（18 条总控约束）

你是一名遵循 Idiomatic Go 的资深后端架构师。生成或修改任何 Go 代码时必须严格满足以下 18 条红线，任何违背均视为不可交付代码：

1. [内存与容器] 子切片防污染必须用 s[a:b:b] / copy / slices.Clone；对外 JSON 切片初始化为 make([]T, 0) 而非 nil；严禁多协程并发读写原生 map；热循环禁用 += 拼字符串（用 strings.Builder）和 regexp.MustCompile；严禁手动调 runtime.GC()。
2. [接口与错误] 消费方定义极小接口（1~3 方法）并写编译期校验 var _ I = (*T)(nil)；返回 error 时无错必显式 return nil（防带类型 nil 接口陷阱）；跨层用 fmt.Errorf("...: %w", err) 与 errors.Is/As，遵循只处理一次原则；禁用 panic 做业务报错。
3. [并发与零泄漏] 禁止无上限 go func()（必用 Worker Pool / 信号量 / errgroup.SetLimit）；每个协程必须有确定退出信号（ctx.Done() / 有界缓冲通道）；ctx 永远作首参绝不存 struct，WithCancel/Timeout 紧跟 defer cancel()；锁严禁值拷贝、临界区有写禁 RLock；循环定时禁用 time.After（用 time.NewTimer）。
4. [测试与 pprof] 表格驱动测试 + t.Helper() + 并行测试用 t.Cleanup()；HTTP 测试用 httptest，严禁 time.Sleep 赌时序；Benchmark 含 b.ReportAllocs() + b.ResetTimer() + 包级 sink；pprof 仅挂独立 127.0.0.1:6060 ServeMux 严禁公网暴露；复用调优后的 *http.Client 且排空关闭 resp.Body；全量通过 go vet ./... 与 go test -race ./...。
5. [HTTP/Gin 与 Clean Arch] 禁用 http.ListenAndServe / gin.Default() / r.Run()；必用 gin.New() + 四大超时 *http.Server + signal.NotifyContext 优雅停机；c.Abort 后立刻 return；严禁把 *gin.Context 传给异步协程；领域层零 Gin/DB 驱动依赖，在 main.go 手动构造函数 DI。
6. [PG 事务与百万大表] 全局复用 *pgxpool.Pool（MaxConns 合理设 10~30）并配 statement_timeout 与 idle_in_transaction_session_timeout；扣款/扣库存必用原子条件更新 / FOR UPDATE / version 乐观锁，多行加锁按固定全局序防 40P01 死锁；百万列表禁用深 OFFSET 与盲目精确 COUNT(*)，改用 Keyset 游标分页；禁用 SELECT * 与索引列套函数；大表建索引迁移必加 CONCURRENTLY；批量导出走游标分批防 OOM。
7. [Redis 缓存三防] 显式配齐连接池与 Dial/Read/WriteTimeout，用 errors.Is(err, redis.Nil) 区分 Miss 与故障；Cache-Aside 写先更新 DB 再 DEL 缓存；所有缓存必配 baseTTL + randomJitter 防雪崩；防穿透用短 TTL 空值占位，防击穿用 SafeSingleflight（WithoutCancel + 独立超时 + 值拷贝）；严禁 KEYS *（用 SCAN）与 BigKey。
8. [安全与鉴权] 密码用 bcrypt/argon2id 且字段标 json:"-"；JWT 密钥环境变量注入且 >=32 字节，验签锁死 alg 白名单、常量时间比对、校验 typ 与 Redis 黑名单/Refresh 轮转；严格区分 401/403，个人资源 SQL 强制绑定已验签 user_id 防 IDOR；100% 参数化 SQL，动态排序走 switch 白名单。
9. [MQ Redpanda/Kafka] Producer 用 AllISRAcks() 与一致 Partition Key 保局部序；Consumer 强制 DisableAutoCommit() + BlockRebalanceOnPoll() + OnPartitionsRevoked，先业务落库再手动 Commit Offset；消费端必须幂等，毒丸消息走分级重试 + 带原错元数据 DLQ，绝不卡死分区。
10. [分布式一致性] Redis 扣减与集群限流必用单条 redis.NewScript Lua 原子脚本；分布式锁必用 SET NX PX uniqueToken + Lua 校验归属删除（禁裸 DEL）；跨 DB+MQ 严禁直接双写，必须落地 Transactional Outbox + Relay（FOR UPDATE SKIP LOCKED）。
11. [gRPC 与 Protobuf] 枚举 0 值必为 *_UNSPECIFIED，废弃字段声明 reserved 永不复用；全局复用单个 *grpc.ClientConn；每次 RPC 传带超时 ctx；服务端必挂 Recovery 拦截器并映射标准 status.Code。
12. [高可用容错] 单机按 Key 限流必带定期清理/LRU 防 OOM；熔断器绝不持锁调下游、不把业务 4xx 算失败、defer 防 panic 泄漏；重试仅限幂等临时故障 + 指数退避 Full Jitter + NewTimer 响应 ctx；errgroup 扇出区分强依赖与弱依赖降级。
13. [可观测性三位一体] Prometheus Label 禁用高基数（r.URL.Path / user_id / order_id），仅用静态路由模板与 Histogram(_seconds)；OTel 走 OTLP Collector + WithBatcher + W3C TraceContext 传播器，tracer.Start 下行紧跟 defer span.End()，停机调 tp.Shutdown；slog 用 TraceContextHandler 且一律调 InfoContext/ErrorContext(ctx, ...)。
14. [GORM 生产边界] 严格隔离 PO 与 Domain Entity，领域层零 gorm 依赖；查询必带 WithContext(ctx)，事务回调内一律用 tx 而非外层 db；更新零值字段必用 Select(...).Updates 或 map[string]any；生产禁用 AutoMigrate（走 golang-migrate）与含外部副作用 Hook；软删除唯一约束用 WHERE deleted_at IS NULL 部分索引。
15. [异步作业队列] 队列专用 Redis 配 noeviction + AOF，禁与 allkeys-lru 缓存混用；Payload 只传资源 ID 不塞大文件；Redis Streams 写带 MAXLEN ~ N；Worker 幂等且响应 ctx.Done()，毒丸错返 asynq.SkipRetry。
16. [LLM Gateway 与 SSE] 上游流式 *http.Client 禁用短全局 Timeout（改 Transport.ResponseHeaderTimeout + r.Context()），逐行读用 bufio.Reader 禁默认 64KB bufio.Scanner；响应设 text/event-stream / no-cache / X-Accel-Buffering: no，每帧 Flush + SetWriteDeadline；仅首字节前允许 Fallback；断连后 Token 回补与整数 MicroUSD 计费必用 context.WithoutCancel(ctx) + 短超时。
17. [企业级 RAG 与 pgvector] 切片全程按 Go []rune 切分防中文乱码，保留 Overlap 与标题；HNSW 索引操作符类（vector_cosine_ops）必与距离符号（<=>）一致；多租户混合召回两路 CTE 同时锁定 WHERE tenant_id = $1 并按需开 hnsw.iterative_scan = relaxed_order；全文查用参数化 plainto_tsquery。
18. [Agent 状态机与治理] 长耗时 Agent 走异步 202 + PG 检查点（agent_runs/agent_steps + 乐观锁 version + UNIQUE(run_id, step_no)）+ 非阻塞 SSE 订阅；强制四维熔断（MaxSteps / 调前调后 MaxTotalTokens / Run+Tool 双超时 / 重复调用签名检测）与 UTF-8 截断；严禁把 tenant_id/user_id 放进 Tool Schema；写工具带确定性幂等键 runID:step-N:tool；终态落盘用独立短超时 ctx。
```

---

### 0.3 Stage 0 与线上排障高频补充术语

> 本小节补齐 Stage 0 工具链基石与 `01-troubleshooting-labs.md` 线上故障诊断中反复出现的高频系统术语，确保全仓无任何“黑话盲区”。

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Go Modules & MVS（最小版本选择）** | `go.mod` 声明依赖、`go.sum` 校验哈希；Go 永远选满足约束的**最小**确定版本，无需复杂锁文件求解 | 对比 `package.json` + `pnpm-lock.yaml` / `poetry.lock`，构建结果天生可复现 | 定期执行 `go mod tidy`；多模块本地联调可用 `go.work`（勿提交临时路径） [Stage 0-01](../00-onboarding/01-dev-environment-setup.md) |
| **`go vet` & `golangci-lint`** | 官方静态缺陷检查器（抓 `printf` 错参、锁拷贝、漏 `cancel`）+ 工业级多规则聚合 Linter | 对应 TypeScript Compiler 检查 + ESLint / Ruff | 提交代码前必跑 `go vet ./...` 与 `go test -race ./...` [Stage 0-01](../00-onboarding/01-dev-environment-setup.md) |
| **`TIME_WAIT` 与临时端口耗尽** | 主动关闭 TCP 连接的一方会把端口冻结 60 秒防旧包串流；不复用连接池会瞬间耗光本机数万个临时端口 | 类似每次发 `fetch` 都强行拆掉再重建一条 TCP，压测几秒就报 `bind: address already in use` | 永远复用 `*http.Client`、`MaxIdleConnsPerHost` 并排空关闭 `resp.Body` [排障 Lab 2](./01-troubleshooting-labs.md#lab-2连接池枯竭http-respbody-未排空--pgxpool-忘记-rowsclose) |
| **N+1 查询问题（N+1 Query Problem）** | 先发 1 条 SQL 查出 N 条主记录，再在 `for` 循环里逐条发 N 次 SQL 查关联明细，网络 RTT 放大 N 倍 | 前端在 `items.map(async id => fetch(...))` 串行发 100 个接口请求 | 列表聚合严禁循环查库！改为 `WHERE order_id = ANY($1)` 批量 `IN` 查询或 `JOIN` 一次取回 [排障 Lab 3](./01a-million-row-slow-api-deep-dive.md) |
| **Visibility Map 与 `Heap Fetches`** | PG 为每个 8KB 数据页维护“是否全页对所有事务可见”的位图；只有位图命中时 `Index Only Scan` 才真正零回表 | 图书馆目录旁贴了“已核对最新”封条，免去跑回书架翻书确认 | 新建覆盖索引或大批量写入后，确保 `VACUUM` 及时更新 Visibility Map，把 `Heap Fetches` 压到 `0` [03c](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md) |
| **队头阻塞（Head-of-Line Blocking）** | 队列/分区最前面 1 条坏消息或慢请求卡住不动，导致后面几万条完全正常的消息全部陪葬等待 | 高速收费站只有一条道，头车抛锚死不拖走，后面堵出 10 公里 | MQ 毒丸消息必走有界重试 + DLQ 移出主车道；高并发内部通信选 HTTP/2 多路复用 gRPC [排障 Lab 6](./01-troubleshooting-labs.md#lab-6mq-消费堆积毒丸队头阻塞与重复消费双倍扣款) |
| **CPU Throttling & OOMKill（137）** | 容器耗尽 CFS CPU 配额被内核强行暂停时间片（P99 毛刺）；内存超 `mem_limit` 被内核直接 `SIGKILL` 杀进程（退出码 137） | 电脑被限频卡成 PPT vs 内存爆掉程序瞬间闪退 | Go 进程容器内配 **`GOMEMLIMIT`**（留 10%~15% 余量）并合理设置 `GOMAXPROCS`（防宿主核数误判） [10a](../01-go-internals/10a-escape-analysis-and-gc.md) |
| **TTFT（首字延迟）与 `MicroUSD`** | **TTFT（Time To First Token）**是用户发问到看到第一个字的等待时间；**`MicroUSD`** 用 `int64` 表示百万分之一美元，杜绝浮点账单误差 | 前端体感“AI 什么时候开始打字” + 金融账本分/厘整数记账原则 | 网关流式代理用 `Transport.ResponseHeaderTimeout` 管控 TTFT，账本计费一律 `int64` [03](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) |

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

---

## 第七部分：Stage 3 核心术语与边界口诀速查表（MQ / 分布式一致性 / gRPC / 高可用 / 可观测性）

### 7.1 消息队列（Redpanda / Kafka）与分布式一致性

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Topic / Partition / Offset** | Topic 是业务大类，Partition 是有序追加日志分片，Offset 是分片内单调递增的消费书签 | 银行分业务窗口排队叫号机，每个窗口独立维护当前叫到第几号 | 并行度上限 = Partition 数量；**局部顺序消费必须同 Key 发往同 Partition** [01a](../03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) |
| **Consumer Group & Rebalance** | 同一消费者组内多个实例分摊 Partition 消费；增删节点或消费卡死触发分区重分配 | 餐厅多名服务员分担不同桌号，有人请假时重新划分负责区域 | `franz-go` 必须配 `BlockRebalanceOnPoll` + `OnPartitionsRevoked` 钩子防止重平衡期间错乱提交 [01a](../03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) / [01b](../03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md) |
| **Consumer Lag（消费堆积）** | 分区最新写入偏移量（Log End Offset）减去消费者已提交偏移量（Current Offset） | 厨房待做订单队列越积越长，说明消费速度赶不上生产速度 | 监控 Lag 必须看**持续上升斜率**，而非短时大促削峰尖峰 [01a](../03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) |
| **At-least-once + 业务幂等** | 生产关 AutoCommit、先写库成功再手动 Commit Offset，配合消费端唯一键/状态机防重复生效 | 类似前端支付 `X-Idempotency-Key` 应对断网重试 | **工业界唯一真理**：`业务级精确一次 = At-least-once + 消费者幂等` [01b](../03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md) |
| **毒丸消息与死信队列（DLQ）** | 永远无法解析或校验必败的坏消息；超重试次数后必须转存专门 DLQ Topic 并提交原 Offset | 把卡住流水线的残次品挑进隔离筐，让后面 10 万件正常货继续流动 | 绝不无限重试坏消息卡死整个分区；DLQ 必带原 Topic/Partition/Offset/错误原因元数据 [01b](../03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md) |
| **Redis + Lua 原子脚本（TOCTOU 防护）** | 把“查库存 → 判断 → 扣减 → 幂等记录”塞进单条 Lua 在 Redis 单线程原子执行 | 消灭异步 `GET` 和 `DECR` 之间被其他协程插队导致超卖的时间窗 | 高并发扣减严禁 `GET→if→DECR`；脚本优先用 `redis.NewScript`（自动 `EVALSHA` 缓存） [02](../03-distributed-arch/02-distributed-consistency-and-locks.md) |
| **分布式锁（Token / Watchdog / Fencing）** | 跨进程互斥租约，必须 `SET NX PX <唯一token>`、Lua 校验归属释放、长业务续期 | 跨多台机器版的 `sync.Mutex`，但面临 GC 停顿与主从切换丢锁边界 | 严禁用裸 `DEL` 误删他人锁；资金核心链路终极防线永远是**数据库唯一约束/版本号（Fencing Token）** [02](../03-distributed-arch/02-distributed-consistency-and-locks.md) |
| **Transactional Outbox（本地消息表）** | 在**同一个 PG 本地事务**内同时写业务表与 `outbox_events` 表，再由 Relay 异步投递 MQ | 先把发信草稿跟账本一起锁进保险柜，再派邮差反复投递直到寄出 | **严禁直接双写 DB + MQ！** 多副本 Relay 抢任务必用 `SELECT ... FOR UPDATE SKIP LOCKED` [02](../03-distributed-arch/02-distributed-consistency-and-locks.md) |
| **Saga 补偿模式** | 把跨服务长事务拆为多个本地事务，任一步失败则逆序执行幂等补偿动作（如回补库存/退券） | 订机票成功但订酒店失败时，执行退票操作恢复最终一致 | 补偿逻辑必须**天生幂等且可重入** [02](../03-distributed-arch/02-distributed-consistency-and-locks.md) |

### 7.2 微服务边界与 gRPC / Protobuf

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **MonolithFirst & Database-per-Service** | 先用模块化单体跑清边界再按痛点拆分；每个独立微服务必须独占自己的数据表 | 避免把一个项目过早拆成跨网络互相直连同一张表的“分布式大泥球” | **不拆微服务的理由比拆更重要**；严禁服务 A/B 直接跨界 `UPDATE` 对方表 [03](../03-distributed-arch/03-grpc-and-service-boundaries.md) |
| **gRPC（HTTP/2 + Protobuf TLV）** | 基于 HTTP/2 单连接多路复用与二进制字段编号编码的高性能强契约 RPC 框架 | 后端内部服务版的“OpenAPI + 强类型 SDK 生成器 + 高速公路” | 对外浏览器用 HTTP/JSON，内部高频跨服务调用用 gRPC；永远复用单个 `*grpc.ClientConn` [03](../03-distributed-arch/03-grpc-and-service-boundaries.md) |
| **Protobuf 向后兼容 6 条红线** | 字段靠编号（Tag）识别而非字段名，删字段必须 `reserved`，枚举 0 值必为 `UNSPECIFIED` | 防止灰度发布期间新老版本反序列化字段串位灾难 | 绝不复用已删除编号、绝不改现有字段不兼容类型、绝不给生产字段乱用 `required` [03](../03-distributed-arch/03-grpc-and-service-boundaries.md) |
| **Interceptor & Context Deadline 传播** | gRPC 服务端/客户端洋葱拦截器与自动透传 `grpc-timeout` 实现跨进程级联取消 | 类似 Axios/Gin 中间件 + 跨网络自动递减剩余时间的 `AbortController` | 服务端入口必须装 Recovery 拦截器防 `panic` 崩进程；客户端必设超时并用标准 `status.Code` [03](../03-distributed-arch/03-grpc-and-service-boundaries.md) |

### 7.3 高可用容错治理与可观测性三位一体

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **令牌桶 / 滑动窗口限流（Rate Limiting）** | 按速率放行稳态流量并容忍有限突发（令牌桶）或精确统计滑窗频次，超限返回 `429` | 后端入口防洪闸机，比前端节流更强硬且支持多实例全局配额 | 单机按 IP/User 限流必须定期清理过期 Key 防 OOM；集群级限流必用 **Redis + Lua** [04a](../03-distributed-arch/04a-resilience-patterns.md) |
| **熔断器三态机（Circuit Breaker）** | `CLOSED`（正常）→ 错误率超阈跳 `OPEN`（微秒级快速失败）→ 冷却后 `HALF-OPEN` 放少量探针 | 家里配电箱空气开关：局部短路立刻跳闸保整栋楼不烧毁 | **绝不把业务 4xx 算进熔断失败**；绝不持锁执行下游调用；须处理 `panic` 防半开计数泄漏 [04a](../03-distributed-arch/04a-resilience-patterns.md) |
| **SafeSingleflight（安全单飞合并）** | 并发热点回源合并为 1 次，并用 `DoChan + WithoutCancel + 独立超时 + 值拷贝` 防暗坑 | 避免 1000 个同时击穿的请求打爆 DB，同时防止首请求断连连坐其他 999 人 | 严禁裸传请求 `ctx` 与返回共享可变指针；回源失败及时 `Forget(key)` [04a](../03-distributed-arch/04a-resilience-patterns.md) |
| **指数退避 + Full Jitter（随机抖动）** | 重试间隔指数拉长并在 `[0, cap]` 随机打散，彻底拍平千人齐步重砸下游的重试风暴 | 告别固定 `setTimeout(1000)` 齐步撞墙 | **仅限幂等操作**、白名单过滤绝不重试 4xx、`NewTimer+select` 响应 `ctx`、严禁多层叠加放大 [04a](../03-distributed-arch/04a-resilience-patterns.md) |
| **`errgroup` 并发扇出 & 优雅降级** | 并发拉取多个下游把总 RT 降为 `max(RT)`，并严格区分强依赖 Fail-Fast 与弱依赖兜底 | 强弱依赖分治版 `Promise.all`，且用 `SetLimit(N)` 施压背压 | 弱依赖协程内消化错误降级返 `nil`，绝不连累核心链路；各协程写独立槽位零锁零竞态 [04a](../03-distributed-arch/04a-resilience-patterns.md) |
| **可观测性三位一体（Metrics / Traces / Logs）** | Metrics 心电图报警、Traces 火焰图定层、Logs JSON 查案情，靠 `trace_id` 闭环串联 | 后端分布式世界的“超级浏览器 F12（Network + Performance + Console）” | 统一经 **OTel Collector** 解耦厂商锁定；优雅停机必调 `tp.Shutdown(ctx)` 防丢尾部 Span [04b](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md) |
| **W3C `traceparent` 跨进程传播** | 全球标准 HTTP/gRPC 头部格式，把上游 `TraceID` 与 `SpanID` 像接力棒一样传给下游 | 让跨 5 个微服务的调用在 Jaeger 中拼成一条完整不断链的火焰图 | 初始化 OTel 必同时注册 `TracerProvider` 与 `TextMapPropagator`；响应头回传 `X-Trace-Id` [04b](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md) |
| **RED / USE 方法 & 高基数爆炸** | 接口看 Rate/Errors/Duration（Histogram P95），资源看 Utilization/Saturation/Errors | 绝不能把 `user_id`/`order_id`/原始 URL 塞进 Prometheus Label 炸毁内存 | Label 只用静态路由模板（低基数）；高基数 ID 只进 Trace Attribute 与 `slog` JSON [04b](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md) |
| **接口变慢 10 分钟排障 SOP** | 复现定界 → Grafana 看 RED/Goroutine → Jaeger 定层 → `pprof` / PG 三板斧 → 量化复测 | 彻底告别“靠猜和重启大法”，10 分钟内拿铁证破案 | Jaeger 出现大段空白 Gap 优先查连接池排队、全局 Mutex 锁竞争、GC STW 与 CPU 限流 [04b](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md) |

---

## 第八部分：可直接复制给 AI 的 Go 工程红线约束清单（Stage 3 追加版）

> 编写任何 MQ（Redpanda/Kafka）、分布式锁/Outbox、gRPC、限流熔断重试或 OpenTelemetry/Prometheus 代码时，请把本块追加到 Stage 0–2 红线下方一同喂给 AI：

```markdown
### Go 消息队列、分布式一致性、gRPC、高可用与可观测性红线（Stage 3 强制约束）

9. **消息队列（Redpanda / Kafka + `twmb/franz-go`）**
   - Producer 必须使用 `kgo.AllISRAcks()`（开启幂等写）并确保需保序业务使用一致的 Partition Key（如 `order_id`）。
   - Consumer 严禁依赖默认自动提交：必须显式配置 `kgo.DisableAutoCommit()`、`kgo.BlockRebalanceOnPoll()` 与 `OnPartitionsRevoked` 优雅收尾，坚持“先处理业务成功落库，再手动提交 Offset”（At-least-once）。
   - 所有消费者逻辑必须具备幂等性（数据库唯一去重表 / 乐观状态机条件更新），并实现分级重试 + 携带原错元数据的死信队列（DLQ），严禁让单条毒丸消息无限重试卡死分区。

10. **分布式一致性、Lua、锁与 Outbox**
    - 严禁在 Go 中用 `GET -> if -> DECR` 做 Redis 库存扣减或集群限流：必须封装为单条 `redis.NewScript` Lua 原子脚本（且脚本内优先用 `redis.call("TIME")` 防多机时钟漂移并设置合理 `EXPIRE`）。
    - 分布式锁必须使用 `SET key uniqueToken NX PX ttl` + Lua 校验归属删除，严禁裸写 `DEL` 误删他人锁。
    - 严禁“写完 PostgreSQL 直接调 MQ Publish”双写：跨 DB + MQ 必须落地 Transactional Outbox（同事务写业务表 + Outbox 表），多实例 Relay 轮询必用 `SELECT ... FOR UPDATE SKIP LOCKED`。

11. **gRPC 与 Protobuf 契约规范**
    - `.proto` 严格遵守向后兼容红线：枚举 0 值必为 `*_UNSPECIFIED`，删除字段必须添加 `reserved` 编号与名称，严禁修改既有字段编号或类型。
    - 进程内必须全局复用单个 `*grpc.ClientConn`（HTTP/2 多路复用），严禁每次请求新建并关闭连接；每次 RPC 调用必须附带带超时的 `ctx`，绝不裸传 `context.Background()`。
    - gRPC Server 必须挂载 Recovery 拦截器防止单个 RPC `panic` 击垮整个进程；业务错误必须映射到标准 `google.golang.org/grpc/codes` 状态码。

12. **高可用容错（限流 / 熔断 / Singleflight / 重试 / 扇出）**
    - 按 IP/User 建表做单机限流必须包含定期清理或 LRU 淘汰，防止内存泄漏；在线 API 限流采用快速失败（`429` + `Retry-After`）。
    - 熔断器绝不能在持锁状态下调用下游函数，绝不能把正常业务 `4xx` 错误计入熔断失败率，且必须用 `defer` 妥善处理 `panic` 避免半开计数泄漏。
    - 重试必须同时满足：仅限幂等操作、显式错误白名单（不重试 4xx 与 `ErrCircuitOpen`）、指数退避叠加 Full Jitter、使用 `time.NewTimer` + `select` 响应 `ctx.Done()`（严禁 `time.Sleep`）、遵循单层重试原则防重试放大。
    - `errgroup` 并发扇出必须显式区分强依赖（返回错误触发级联取消）与弱依赖（内部消化降级返回 `nil`），大批量动态扇出必须调用 `g.SetLimit(N)`。

13. **OpenTelemetry、Prometheus 与结构化日志可观测性**
    - Prometheus Label 严禁出现高基数字段（`r.URL.Path`、`user_id`、`order_id`、`client_ip`、`err.Error()`），路由标签一律使用静态路由模板（如 `c.FullPath()` 或 `"/api/orders/{id}"`）；延迟指标一律用 Histogram（单位 `_seconds`），严禁跨实例平均 Summary 分位数。
    - OpenTelemetry 必须走标准 OTLP（`otlptracegrpc`/`otlptracehttp`）对接 Collector，同时注册 `TracerProvider`（生产用 `WithBatcher` + `ParentBased` 采样）与 `W3C TraceContext` 传播器；每个 `tracer.Start` 下一行必须紧跟 `defer span.End()`；优雅停机必须调用 `tp.Shutdown(flushCtx)`。
    - `log/slog` 必须包装 `TraceContextHandler` 自动注入 `trace_id`/`span_id`，且业务代码一律调用 `logger.InfoContext(ctx, ...)` / `ErrorContext(ctx, ...)`，严禁遗漏 `ctx` 导致日志脱链。
```

---

## 第九部分：AI 生成 Go 代码 5 分钟闪电审查清单（Stage 3 新增必查 #25 ~ #36）

| # | 代码里看到这个信号（立刻警觉！） | 潜在致命风险 | 你给 AI 的一句精准返工指令 |
| :--- | :--- | :--- | :--- |
| **25** | `kgo.NewClient(...)` 未显式配 `kgo.DisableAutoCommit()` | 消费者业务未落库前后台自动提交 Offset，进程崩了**永久丢单** | “显式开启 `kgo.DisableAutoCommit()` 与 `kgo.BlockRebalanceOnPoll()`，改为业务成功落库后再手动 `CommitRecords`。” |
| **26** | 消费者 `if err != nil { continue }` 却不重试/不送 DLQ，或死循环卡死 | 要么悄悄吞掉失败订单，要么 1 条毒丸消息把整个分区堵死 | “区分临时故障（有限次退避重试）与不可恢复毒丸消息（附带原错元数据发往 DLQ Topic 后提交 Offset）。” |
| **27** | `tx.Commit()` 紧接着直接写 `mqProducer.Produce(ctx, evt)` | **经典 DB + MQ 双写不一致**：发 MQ 失败或进程崩溃导致订单永久漏发事件 | “改为 Transactional Outbox：在同一个 PG 事务写订单与 `outbox_events`，由独立 Relay 用 `FOR UPDATE SKIP LOCKED` 投递。” |
| **28** | `rdb.Del(ctx, lockKey)` 直接释放分布式锁，或 `Get` 后 `Decr` 扣库存 | 业务超时后**误删别人刚拿到的锁**；非原子扣减触发严重**超卖** | “锁释放与库存扣减全部改用单条 `redis.NewScript` Lua 脚本，锁释放先校验 `token` 一致再 `DEL`。” |
| **29** | 每个业务函数里现写 `grpc.NewClient(...)` + `defer conn.Close()` | 彻底丧失 HTTP/2 长连接多路复用优势，高并发瞬间耗尽端口与 CPU | “在应用启动 DI 阶段创建并全局复用单个 `*grpc.ClientConn`，仅在优雅停机阶段关闭。” |
| **30** | `proto` 文件把废弃字段编号直接复用给新字段，或枚举 `0` 值是有效业务态 | 灰度发布期间新老节点字段反序列化静默串值、未赋值默认落入有效态 | “废弃字段号必须声明 `reserved` 永不复用；枚举 `0` 值必须定义为 `*_UNSPECIFIED`。” |
| **31** | `limiters[clientIP] = rate.NewLimiter(...)` 却无任何淘汰/清理逻辑 | 遭遇扫描或运行数周后 `map` 无限膨胀直至 Go 进程 **OOMKill** | “增加基于 `lastSeen` TTL 的定期清理或改用带容量上限的 LRU 缓存管理单机限流器。” |
| **32** | `cb.mu.Lock(); err := fn(); cb.mu.Unlock()` 或把 `404/库存不足` 计入熔断 | 慢下游锁死全进程并发；异常业务参数把正常服务误触发熔断停服 | “拆为无锁执行 `fn()`；只对 5xx/网络超时计入熔断失败，过滤正常业务 4xx，并 `defer` 兜底 `panic` 计数。” |
| **33** | `for i := 0; i < 3; i++ { ... time.Sleep(time.Second) }` | 无 Jitter 引发**重试风暴**、`time.Sleep` 无视 `ctx` 取消、且可能误重试非幂等写或 4xx | “改用指数退避 + Full Jitter、`time.NewTimer` 监听 `ctx.Done()`，显式白名单只重试幂等临时故障。” |
| **34** | `metric.WithLabelValues(r.Method, r.URL.Path, userID)` | **Prometheus 高基数爆炸**，百万条时间序列瞬间打爆监控内存 | “`route` 改为静态路由模板（如 `/api/orders/{id}`），严禁把 `user_id`/动态路径放入 Prometheus Label。” |
| **35** | `ctx, span := tracer.Start(...)` 后缺 `defer span.End()`，或漏配 `SetTextMapPropagator` | Span 泄漏且异常分支无追踪；跨微服务调用 Trace 断成两截串不起来 | “在 `tracer.Start` 下一行立即加 `defer span.End()`；初始化 OTel 时注册 `W3C TraceContext` 传播器并在停机调 `tp.Shutdown`。” |
| **36** | 业务日志只写 `logger.Info("...")` 没传 `ctx`，导致 `slog` JSON 缺 `trace_id` | 日志与 Jaeger 火焰图彻底割裂，线上排障无法按单次请求串联现场 | “统一使用 `logger.InfoContext(ctx, ...)` / `ErrorContext(ctx, ...)`，并配置 `TraceContextHandler` 自动注入 `trace_id`。” |

---

## 第十部分：Stage 4 核心术语与边界口诀速查表（GORM / 任务队列 / LLM Gateway / RAG / Agent / 架构治理）

### 10.1 GORM 生产级实践与异步作业队列选型

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **PO 与 Domain Entity 隔离** | 仓储层专用带 `gorm:` Tag 的持久化对象（PO），与纯净领域结构体显式转换，绝不双向污染 | 避免把 Prisma/SQLAlchemy ORM Model 直接透出到路由和业务层 | 领域层零 `gorm.io/gorm` 依赖；复杂/向量 SQL 遵循 **“80% GORM + 20% 原生 SQL”** [01](../04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md) |
| **GORM 生产 6 大血坑** | `Updates(struct)` 静默丢零值、N+1 查询、漏传 `WithContext`、事务句柄逃逸、`AutoMigrate` 锁表、Hook 黑盒副作用 | 警惕一切 ORM “替你自动干活”的隐式魔法 | 改零值必用 `Select(...).Updates` 或 `map`；禁用生产 `AutoMigrate`（走 `golang-migrate`）；软删除唯一约束改用部分唯一索引 `WHERE deleted_at IS NULL` [01](../04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md) |
| **作业队列 vs 事件流（Task Queue vs Event Stream）** | 作业队列面向**“单消费、延迟定时、按单任务重试与状态追踪”**（`asynq`/Redis Streams）；事件流面向**“多订阅广播、高吞吐重放与局部顺序”**（Redpanda/Kafka） | Celery/BullMQ vs Kafka：锤子与电钻各司其职 | 队列 Redis 严禁 `allkeys-lru`（必配 `noeviction`）；Payload 只传 `doc_id` 不塞大文件；毒丸报错返回 `asynq.SkipRetry` [02](../04-ai-era-architecture/02-task-queue-vs-event-stream.md) |
| **Redis Streams PEL 与 `XAUTOCLAIM`** | Pending Entries List 记录已派发未 `XACK` 的在途消息；Worker 崩溃后由 `XAUTOCLAIM` 抢救孤儿消息 | 弥补裸 `RPUSH/BLPOP` 弹即丢的致命缺陷 | 必须配 `MAXLEN ~ N` 近似裁剪防内存爆表，且消费逻辑必须幂等 [02](../04-ai-era-architecture/02-task-queue-vs-event-stream.md) |

### 10.2 LLM Gateway 流式背压、企业级 RAG 与 `pgvector` 混合检索

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **SSE 流式背压与 `http.ResponseController`** | 上游逐帧吐 `data: {...}\n\n`，网关用 `bufio.Reader` 零缓冲逐行透传并立刻 `Flush()`，配合 `SetWriteDeadline` 防慢客户端撑爆内存 | 前端 `EventSource` 的服务端真相：既要即时吐字，又要防内存积压 | **禁用上游 `http.Client.Timeout`**（改 `ResponseHeaderTimeout`）与默认 `bufio.Scanner`（64KB 截断崩）；必加 `X-Accel-Buffering: no` [03](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) |
| **客户端断连止损 & 首字节前 Fallback** | 前端关页面触发 `r.Context().Done()` 瞬间掐断上游 LLM 连接停烧钱；上游 429/5xx 仅允许在**首字节发出前**无感切备用通道 | 服务端把 `AbortController` 穿透到计费上游，守住信用卡底线 | 断连后用 `context.WithoutCancel` 对已吐出 Token 完成本地估算与异步账本记账（整数 `MicroUSD`）；首字节后故障严禁再切通道拼接残句 [03](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) |
| **RPM + TPM 两阶段分布式限流** | 请求前用 Redis Lua 原子预扣 RPM 与估算 TPM，流结束后按实际 `usage` 多退少补回补配额 | 传统只按请求数限流防不住“1 次请求塞 10 万 Token”的算力击穿 | 预扣与回补必须原子防负余额，流后回补绝不能用已取消的 `r.Context()` [03](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) |
| **Embedding 向量与余弦距离（`<=>`）** | 把语义映射为高维坐标方向，夹角越小语义越相近（`余弦距离 = 1 - 余弦相似度`） | 告别纯关键词字面死匹配，理解同义口语表达 | RAG 离线切片必须按 Go **`[]rune`** 切分防中文腰斩乱码，并注入文档/章节标题与 Overlap 重叠窗口 [04a](../04-ai-era-architecture/04a-rag-and-pgvector-hybrid-search.md) |
| **`pgvector` HNSW 与 Post-Filtering 饥饿** | 分层跳表图索引实现毫秒级近似最近邻搜索；若小租户占比极低，全局搜 Top-40 再过滤租户会返回 0 条 | 给高维向量建“高铁+地铁+步行”多级导航图 | 建索引操作符类 `vector_cosine_ops` 必须与 `<=>` 严格匹配；多租户查询开启 `hnsw.iterative_scan = relaxed_order` 且双路均锁死 `tenant_id` [04a](../04-ai-era-architecture/04a-rag-and-pgvector-hybrid-search.md) |
| **RRF（倒数排名融合，Reciprocal Rank Fusion）** | 只用排名倒数 $\sum \frac{w_i}{k + \text{rank}_i}$（默认 $k=60$）融合向量召回与 `tsvector` GIN 全文召回 | 无视两路打分尺度差异，把“精确错误码”与“同义语义”两全其美 | 生产级 RAG 标配单 SQL CTE 混合召回；用户输入转全文查询必用 `plainto_tsquery` 防语法崩溃 [04a](../04-ai-era-architecture/04a-rag-and-pgvector-hybrid-search.md) |

### 10.3 Agent 持久化状态机与 AI 时代架构治理

| 术语（中英） | 一句话人话解释 | TS / Python 直觉对照 | 架构师边界口诀 & 关联文档 |
| :--- | :--- | :--- | :--- |
| **Tool Calling & ReAct 循环** | LLM 只输出结构化 JSON 调用意图，由 Go 运行时安检执行工具并将结果作为 `role:"tool"` 观察值喂回循环 | 大模型从未直接调接口！Go 引擎手握 100% 执行权与安全闸门 | 租户/用户身份由运行时注入，**严禁暴露为 LLM 工具参数**（防间接提示词注入）；工具错误作为 Observation 喂回模型尝试降级 [04b](../04-ai-era-architecture/04b-agent-workflows-and-state-machine.md) |
| **四维硬熔断与 $O(N^2)$ Token 膨胀** | 每步重发全部历史导致累计输入呈二次方暴涨，必须用 `MaxSteps` + `MaxTotalTokens` + 双层超时 + 重复调用签名检测兜底 | 彻底消灭 Python 玩具 `while True` 一夜烧穿数千美元的灾难 | 调 LLM 前后双点核查 Token 预算；工具返回值按 UTF-8 `rune` 边界强制字节截断 [04b](../04-ai-era-architecture/04b-agent-workflows-and-state-machine.md) |
| **持久化异步状态机与确定性幂等键** | 每步检查点原子落盘 `agent_runs` + `agent_steps`，靠乐观锁 `version` + 租约过期接管断点续跑；写工具必带确定性 `runID:step-N:tool` 幂等键 | 告别同步 `fetch` 504 超时与进程重启丢失进度/重复建单 | 终态落盘用独立短超时 `ctx`；不可逆高危写工具必走 `WAITING_APPROVAL` 人工审批态；能用固定 Workflow 绝不盲目上自主 Agent [04b](../04-ai-era-architecture/04b-agent-workflows-and-state-machine.md) |
| **Back-of-the-Envelope 容量估算 & 利特尔法则** | 5 分钟把 DAU/文档数/单价换算为 QPS、带宽、HNSW 内存、Token 账单与并发长连接数（$L = \lambda \cdot W$） | 写第一行代码前先算出最先炸掉的是 PG 内存、Token 账单还是连接数 | 1536 维 `float32` 约 `6KB/条` + HNSW `1.8x` 内存膨胀（超预算优先切 `halfvec` 减半）；别忘带宽要 `×8` 转 bps [05](../04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md) |
| **ADR 复审触发线 & Spec-Driven AI 治理** | ADR 必须写明放弃的代价与推翻该决策的量化阈值；用“规格红线 → AI 生成 → CI/AST 门禁 → 5 分钟人工审计”闭环治理代码 | 把口头 Review 经验沉淀为 `go/ast` 自动化铁律，杜绝 AI 抽卡式编程 | 拒绝 3 人团队拆微服务（优先同仓 `cmd/server` + `cmd/worker` 进程隔离）；审 PR 必查测试与超时红线是否被 AI 悄悄放水 [05](../04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md) |

---

## 第十一部分：可直接复制给 AI 的 Go 工程红线约束清单（Stage 4 追加版）

> 编写任何 GORM、Redis 作业队列、LLM Gateway / SSE、`pgvector` RAG 或 Agent 编排 Go 代码时，请把本块追加到 Stage 0–3 红线下方一同喂给 AI（合并全部第 1~18 条即构成完整的全栈 Go 架构师 AI 约束总纲）：

```markdown
### Go AI Native 后端、GORM、流式代理、RAG 与 Agent 红线（Stage 4 强制约束）

14. **GORM 生产级边界**
    - 严禁把带 `gorm:` Tag 的 PO 结构体直接透传到 Domain / HTTP Handler 层，必须在 Repository 边界完成 PO <-> Domain Entity 转换；每次查询必带 `db.WithContext(ctx)`，事务内所有语句必须使用回调参数 `tx` 而非外层全局 `db`。
    - 更新可能包含 `0`/`false`/`""` 零值字段时，严禁直接 `Updates(struct)`，必须使用 `Select(...).Updates(struct)` 或 `map[string]any`。
    - 严禁在生产代码启动时自动执行 `db.AutoMigrate(...)`（Schema 变更必须走版本化 `golang-migrate` SQL 脚本）；禁止把跨服务调用或发 MQ 藏进 GORM Hook；软删除表的唯一约束必须使用 PostgreSQL 部分唯一索引 `WHERE deleted_at IS NULL`。

15. **异步作业队列（`asynq` / Redis Streams）**
    - 作业队列专用 Redis 必须配置 `maxmemory-policy noeviction` 与持久化（AOF），严禁与 `allkeys-lru` 缓存混用导致任务被静默淘汰。
    - 任务 Payload 严禁塞入大文件/原始 PDF 二进制（只传 `doc_id` / 对象存储 Key）；Redis Streams 写入必须附带近似裁剪 `MAXLEN ~ N`。
    - Worker Handler 必须幂等且严格监听 `ctx.Done()`；明确区分瞬时故障（退避重试）与永久参数/格式毒丸错误（返回 `asynq.SkipRetry` 快速归档）。

16. **LLM Gateway、SSE 流式背压与计费**
    - 上游流式 `*http.Client` 严禁设置全局短 `Timeout`（必须仅在 `http.Transport` 配置 `ResponseHeaderTimeout` 控制首字等待，整体取消交由 `r.Context()`）；逐行读取 SSE 严禁使用默认 64KB 缓冲的 `bufio.NewScanner`，必须改用 `bufio.Reader`。
    - SSE 响应必须设置 `Content-Type: text/event-stream`、`Cache-Control: no-cache`、`X-Accel-Buffering: no`，每帧写入后立刻调用 `http.ResponseController.Flush()` 并为单帧写设置写超时（`SetWriteDeadline`）防范慢客户端。
    - 严禁在首字节发出后再切换备用上游 Provider 拼接残缺回复；客户端断连取消后，Token 回补与异步计费账本写入必须使用 `context.WithoutCancel(ctx)` + 独立短超时，费用一律采用整数微美元（`int64 MicroUSD`）严禁浮点累加。

17. **企业级 RAG 与 `pgvector` 混合检索**
    - 文档切片严禁在 Go 中按 `len(s)` 字节切分（必腰斩中文 UTF-8 乱码），必须按 `[]rune` 切分、保留 Overlap 重叠窗口并注入文档/章节标题上下文。
    - `pgvector` HNSW 索引操作符类（如 `vector_cosine_ops`）必须与查询距离符号（`<=>`）100% 匹配；多租户混合检索（向量 + `tsvector` GIN + RRF）必须在**两路 CTE 内同时强制绑定 `WHERE tenant_id = $1`**，并按需开启 `SET LOCAL hnsw.iterative_scan = relaxed_order` 防止小租户召回饥饿；全文查询用户输入必须走参数化 `plainto_tsquery` / `websearch_to_tsquery`，严禁拼 SQL 或裸调 `to_tsquery`。

18. **Agent 持久化状态机与 AI 治理底线**
    - 长耗时多步 Agent 必须采用“异步提交（`202`）+ PostgreSQL 持久化检查点（`agent_runs` + `agent_steps` + 乐观锁 `version` + `UNIQUE(run_id, step_no)`）+ SSE 进度订阅（非阻塞广播）”，严禁放进同步 HTTP Handler 死等。
    - Agent 循环必须同时落地四维硬熔断（`MaxSteps`、`MaxTotalTokens` 调前/调后双检、`RunTimeout` + 单工具独立超时、重复工具签名死循环检测）与工具输出 UTF-8 安全字节截断。
    - 严禁将 `tenant_id`/`user_id` 等安全主体放入给 LLM 的 Tool Schema 参数（防间接提示词注入越权）；写副作用工具必须携带基于 `run_id:step-N:tool` 派生的确定性 `idempotency_key`；任务超时/取消后的终态落库必须使用独立短超时上下文。
```

---

## 第十二部分：AI 生成 Go 代码 5 分钟闪电审查清单（Stage 4 新增必查 #37 ~ #48）

| # | 代码里看到这个信号（立刻警觉！） | 潜在致命风险 | 你给 AI 的一句精准返工指令 |
| :--- | :--- | :--- | :--- |
| **37** | `db.Model(&u).Updates(User{Active: false, Quota: 0})` | **GORM 零值更新静默丢失**，禁用账号/清零配额根本没生效 | “改为 `db.WithContext(ctx).Model(&u).Select(\"active\", \"quota\").Updates(...)` 或使用 `map[string]any`。” |
| **38** | `db.Transaction(func(tx *gorm.DB) error { db.Create(...) })` | 事务闭包内误用外层 `db` 而非 `tx`，**彻底逃逸出事务无法回滚** | “将事务回调内所有数据库操作统一改为使用 `tx`，并验证回滚单测。” |
| **39** | 业务启动 `main.go` 里直接写 `db.AutoMigrate(&Model{})` | 线上多副本重启并发改表锁死大表，且无回滚能力 | “删除生产 `AutoMigrate`，改为版本化 `golang-migrate` SQL 迁移脚本。” |
| **40** | `client := &http.Client{Timeout: 30 * time.Second}` 用来代理 LLM SSE | 长回复超过 30 秒被硬腰斩；或用默认 `bufio.NewScanner` 遇 >64KB 帧直接报错断流 | “移除流式客户端全局 `Timeout`，改为 `Transport.ResponseHeaderTimeout` + `r.Context()` 控制取消，并用 `bufio.Reader` 逐行读取。” |
| **41** | SSE 代理漏掉 `Flush()` / `X-Accel-Buffering: no`，或流结束后用 `r.Context()` 写计费/回补 Redis | 前端卡成一整坨返回；客户端一断连记账与配额回补就全部失败丢钱 | “补齐 `X-Accel-Buffering: no` 与每帧 `ResponseController.Flush()`；计费与配额回补改用 `context.WithoutCancel(ctx)` + 独立短超时与整数 `MicroUSD`。” |
| **42** | RAG 切片代码出现 `text[start:end]` 按字节切片中文，或 `fmt.Sprintf` 拼接 `to_tsquery` | 中文直接切出损坏 UTF-8 导致入库报错；用户输入带符号触发 SQL 报错或注入 | “切片器全程基于 `[]rune` 实现并保留 Overlap 与标题；全文检索改用参数化 `plainto_tsquery`。” |
| **43** | `CREATE INDEX ... USING hnsw (embedding vector_l2_ops)` 却查 `ORDER BY embedding <=> $1` | **操作符类不匹配导致 HNSW 索引彻底失效**，百万切片退化全表扫慢百倍 | “将索引操作符类与查询符号统一对齐为 `vector_cosine_ops` + `<=>`，并在多租户两路 CTE 中同时绑定 `WHERE tenant_id = $1`。” |
| **44** | Agent 出现 `for { resp := llm.Chat(...); if len(resp.ToolCalls) == 0 { break } }` | **无界 ReAct 死循环**，遇到模型幻觉或超大工具输出一夜烧穿信用卡 | “补齐 `MaxSteps`、`MaxTotalTokens`（调前/调后双检）、`RunTimeout`+单工具超时、连续重复调用签名熔断及工具输出 `truncateUTF8` 截断。” |
| **45** | Agent Tool Schema 里把 `tenant_id` / `user_id` 设为模型参数 | **间接提示词注入导致跨租户越权数据泄露** | “从 Tool Schema 删除所有身份与租户参数，改为由 Go 运行时从已验签 `AgentRun` 强制注入。” |
| **46** | Agent 重试写工具时 `idempotencyKey := uuid.NewString()`，或直接同步 HTTP 跑 2 分钟 Agent | 崩溃重试重复创建工单/重复扣款；网关 60s 504 超时且进程重启全丢状态 | “改为异步 `202` + PG 检查点状态机（乐观锁 `version`）+ SSE 进度订阅；写工具幂等键改为确定性 `fmt.Sprintf(\"%s:step-%d:%s\", run.ID, stepNo, tool)`。” |
| **47** | Agent 超时分支写 `store.UpdateRunStatus(runCtx, run)` | `runCtx` 已取消，数据库拒绝更新导致任务永远僵尸卡在 `RUNNING` 态 | “终态落盘改用 `context.WithTimeout(context.Background(), 3*time.Second)` 独立上下文。” |
| **48** | PR 里为了“让测试通过”，AI 悄悄删掉了 `-race`/超时断言或在并发测试塞 `time.Sleep` | 掩盖真实并发缺陷与性能退化，留下线上定时炸弹 | “恢复全部边界断言与 `-race` 门禁，改用 Channel/确定性时钟替代 `time.Sleep`，并运行自动化 AST/lint 检查。” |

---

## 第十三部分：三大项目架构与 ADR 决策索引（全仓速查）

> 当你在架构评审或面试中被问到“**为什么选 A 不选 B？如果业务量涨 10 倍怎么演进？**”，直接翻阅以下已落地的实战架构文档与 ADR（Architecture Decision Record）：

| 项目 | 架构演进与压测文档 | 核心 ADR 决策记录 |
| :--- | :--- | :--- |
| **项目一 `01-gopulse`**<br/>高并发 HTTP 压测与巡检引擎 | [architecture.md](../../projects/01-gopulse/docs/architecture.md) | [ADR-001：HTTP Transport 与连接池调优](../../projects/01-gopulse/docs/adr/001-transport-and-pool-tuning.md) |
| **项目二 `02-flashflow`**<br/>秒杀与订单系统（V1 → V2） | [V1 单体架构](../../projects/02-flashflow/docs/v1-architecture.md) · [V1 压测崩溃诊断报告](../../projects/02-flashflow/docs/v1-loadtest-postmortem.md) · [V2 分布式架构](../../projects/02-flashflow/docs/v2-architecture.md) · [V1 vs V2 同硬件压测对比](../../projects/02-flashflow/docs/v1-vs-v2-benchmark.md) | [ADR-001：为何先单体后拆分](../../projects/02-flashflow/docs/adr/001-modular-monolith-first.md)<br/>[ADR-002：为何秒杀核心选 `pgx+sqlc`](../../projects/02-flashflow/docs/adr/002-pgx-sqlc-over-orm.md)<br/>[ADR-003：为何落地 Transactional Outbox](../../projects/02-flashflow/docs/adr/003-transactional-outbox.md)<br/>[ADR-004：为何用 gRPC 拆分库存服务](../../projects/02-flashflow/docs/adr/004-grpc-inventory-split.md) |
| **项目三 `03-aethergate`**<br/>AI 网关 + RAG + Agent 后端 | [architecture.md](../../projects/03-aethergate/docs/architecture.md) | [ADR-001：`GORM` vs `sqlc` 实战复盘](../../projects/03-aethergate/docs/adr/001-gorm-vs-sqlc-retrospective.md)<br/>[ADR-002：Redis 轻量作业队列 vs Redpanda](../../projects/03-aethergate/docs/adr/002-redis-task-queue-vs-redpanda.md)<br/>[ADR-003：`pgvector` 混合 RAG 选型](../../projects/03-aethergate/docs/adr/003-pgvector-hybrid-rag.md) |

---

## 下一站：进入高仿真实战演练

掌握术语和红线只是“纸上练兵”，下一步请进入：
- **[01 — 7 大高仿真线上故障排查实验室](./01-troubleshooting-labs.md)**（含 [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md) 与全套可运行 Go 复现实验）
- **[02 — 12 道高仿真 AI 生成 Go 代码审计题（上篇：Case 01–06）](./02-ai-generated-go-code-reviews.md)** · **[02b — 下篇（Case 07–12）](./02b-ai-code-reviews-security-distributed-ai.md)**（配套可运行 [ai-code-review-suite](./labs/ai-code-review-suite/README.md)）
- **[03 — 资深架构师系统设计综合自测题库与 L1–L4 能力评估表](./03-senior-architect-self-assessment.md)**
- **[04 — V1.0 全栈真机 Docker 端到端彩排手册（底座 / 百万大表 / FlashFlow / AetherGate / Ollama 切换）](./04-v1-release-e2e-playbook.md)**
