# 02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型

> **所属阶段**：Stage 4A — 异步架构双范式（作业队列 vs 事件流）  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度选型 ADR](./01-gorm-in-production-and-orm-vs-sqlc.md)
> - [01a — 消息队列零基础完全精讲：Kafka/Redpanda 架构模型](../03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md)
> - [01b — MQ 工程可靠性、消费者幂等性与 `twmb/franz-go` 生产实战](../03-distributed-arch/01b-mq-reliability-idempotency-and-franz-go.md)
> - [04a — Redis 底层核心原理与生产级缓存架构](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md)  
> **下一篇**：[03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费](./03-llm-gateway-and-streaming-architecture.md)  
> **配套实验**：[Mini-Lab 1 — GORM 生产 6 大坑现形记、`pgx` 性能基准与 Redis 异步作业队列实战](./labs/lab01-gorm-and-task-queue/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从第一性原理讲清 **事件流（Event Stream，如 Redpanda/Kafka）** 与 **异步作业队列（Task / Job Queue，如 `asynq` / Redis Streams）** 的本质分野，彻底摆脱“手里拿着 Kafka 锤子看什么都是钉子”的单一选型惯性。
- [ ] 能够画出 **`asynq` 底层基于 Redis 5 大数据结构的状态机流转图**（`pending`、`scheduled`、`active` + Lease 租约、`retry`、`archived`），解释加权优先级队列、任务防重与崩溃自动恢复机制。
- [ ] 能够说清为什么生产环境严禁拿裸 `RPUSH/BLPOP` 当队列，并能手写基于 **Redis Streams（`XADD` / `XREADGROUP` / `PEL` / `XAUTOCLAIM` / `XACK`）** 的崩溃防丢作业队列。
- [ ] 能够结合项目二 `FlashFlow`（秒杀事件流）与项目三 `AetherGate`（RAG 切片 + Agent 异步任务）的真实业务约束，熟练运用 **12 维度选型矩阵与决策树** 做出正确的架构选型并讲清演进红线。

---

## 2. TS / Python 心智对照与第一性原理：作业队列 vs 事件流

> **一句话建立直觉**：很多刚学完 Stage 3 Redpanda/Kafka 的同学会疑惑：“既然我已经学会了 Kafka，为什么 AI 后端还要再学一套基于 Redis 的异步任务队列？”  
> 请立刻用下面这个直白的生活类比，在脑海里把这两种截然不同的基础设施彻底分开：
> - **事件流（Event Stream：Kafka / Redpanda）** = **“电视台全天录像带 / 银行顺序流水账本”**：核心是**广播已经发生的不可变业务事实**（如 `order.created` 订单已创建）。录像带存放在大容量磁盘里保留 7 天，订单履约、短信通知、风控、大数据报表 4 个部门**各自拿自己的进度书签（Offset）独立观看互不干扰**，新来的部门甚至可以倒带从 3 天前重放。
> - **异步作业队列（Task / Job Queue：`asynq` / BullMQ / Celery）** = **“餐厅后厨抢单机 + 定时提醒板”**：核心是**派发需要后台执行的指令/重活**（如“把这篇 50 页 PDF 切片并调用 Embedding 模型入库”、“15 分钟后检查这个支付单是否超时”）。每张任务单只需要**任意一位空闲厨师（Worker）抢去干完即销单**；VIP 贵宾单必须**插队优先做**；原料临时缺货（上游 API 429 限流）时自动挂到 **30 秒后重试板**；做到一半厨师晕倒（Worker 进程 OOM 崩溃）时，超时后自动把单子转派给另一位厨师！

前端和 Python 工程师其实早已见过异步作业队列的老熟人——Node.js 的 **BullMQ** 和 Python 的 **Celery**！请看跨语言精准映射：

| 异步作业维度 | TypeScript / Node.js（BullMQ） | Python（Celery + Redis） | Go（`asynq` 生产主流） | Go（原生 `go-redis` Streams） |
| :--- | :--- | :--- | :--- | :--- |
| **底层依赖** | Redis（`LIST`/`ZSET`/`HASH` + Lua 脚本） | Redis / RabbitMQ | **Redis（`LIST`/`ZSET`/`HASH` + Lua 原子脚本）** | **Redis 5.0+ 原生 `Stream` 数据结构** |
| **定义任务处理器** | `new Worker('rag', async job => ...)` | `@app.task(bind=True)` | `mux.HandleFunc("rag:ingest", handler)` | 自写循环调用 `XREADGROUP` + `XACK` |
| **延迟 / 定时执行** | `queue.add(..., { delay: 60000 })` | `task.apply_async(countdown=60)` | `asynq.ProcessIn(time.Minute)` / `asynq.Scheduler` | **原生不支持**，需自己加 `ZSET` 定时轮询搬运 |
| **优先级插队** | `{ priority: 1 }` | 多队列路由 | **内置多队列权重**：`critical:6, default:3, low:1` | 需多条 Stream 自己实现权重调度 |
| **失败退避重试与死信** | `{ attempts: 5, backoff: 'exponential' }` | `autoretry_for` + `retry_backoff` | **内置指数退避 + `MaxRetry` + `SkipRetry` + `Archived` 死信** | 需自己维护重试次数与死信 Stream |
| **Worker 崩溃防丢** | Lock 超时自动重入队（Stalled Job） | `acks_late=True` + visibility timeout | **内置 Lease 租约续期 + 超时自动恢复** | **内置 PEL 待确认列表 + `XAUTOCLAIM` 接管** |

---

## 3. 核心原理深度剖析

### 3.1 为什么生产环境严禁拿裸 Redis `RPUSH` + `BLPOP` 当队列？

刚接触 Redis 的后端新人，最容易写出这样一段“看似聪明”的 5 行队列代码：
- 生产者：`rdb.RPush(ctx, "rag:jobs", payloadJSON)`
- 消费者：`rdb.BLPop(ctx, 0, "rag:jobs")`

**为什么这 5 行代码上线必丢任务？**
因为 `BLPOP` 是**破坏性读取（Pop-and-Delete）**！
1. 下午 3:00:01，Worker-1 执行 `BLPOP`，Redis **立刻把这条任务从内存里彻底删除**，通过网络发给 Worker-1；
2. 下午 3:00:02，Worker-1 刚解析完 PDF 第 1 页，宿主机内存不足被系统 `OOM Kill` 强杀，或者发版重启被强制终止；
3. **结局**：这条客户上传的文档处理任务**既没有完成，也不在 Redis 里了，从宇宙中永久凭空消失！**

除此之外，裸 `LIST` 还完全缺失：**延迟/定时调度、多优先级防饿死、指数退避重试、任务去重、死信归档与队列状态可观测性**。要补齐这些能力，工程界有两条经过大规模验证的成熟路径：
- **路径 A（最推荐业务首选）**：直接使用 Go 生态最成熟的 Redis 作业队列框架 **`github.com/hibiken/asynq`**；
- **路径 B（轻量可控/理解底层）**：基于 Redis 5.0+ 原生数据结构 **`Redis Streams`** + `go-redis/v9` 自己构建带 PEL 确认机制的轻量队列。

---

### 3.2 拆透黑盒：`asynq` 如何用 Redis 5 大数据结构构建工业级状态机？

`asynq` 之所以在 Go 社区广受好评，不是因为它有什么神秘黑魔法，而是因为它极其优雅地利用 **Redis 原子 Lua 脚本**，把一个任务的完整生命周期拆解成了 **5 个状态集合**（每个状态对应最契合的 Redis 原生数据结构）：

```mermaid
stateDiagram-v2
    [*] --> Scheduled: 入队带 ProcessIn / ProcessAt<br/>(Redis ZSET, score=执行时间戳)
    [*] --> Pending: 立即入队 Enqueue()<br/>(Redis LIST, FIFO 等待抢单)

    Scheduled --> Pending: 后台 Forwarder 协程每秒扫描<br/>到点后原子迁移到 Pending

    Pending --> Active: Worker 按队列权重原子弹出<br/>(Redis LIST + Lease 租约 ZSET)

    Active --> Completed: Handler 返回 nil<br/>(删除或写入 completed ZSET 留痕)
    Active --> Retry: Handler 返回普通 error 且未超 MaxRetry<br/>(Redis ZSET, score=当前时间+退避秒数)
    Active --> Archived: 超过 MaxRetry 或返回 asynq.SkipRetry<br/>(Redis ZSET 死信归档，支持人工重跑)
    Active --> Pending: Worker 崩溃断连且 Lease 租约过期<br/>(Recoverer 协程自动捞回重跑!)

    Retry --> Pending: 退避时间到达，自动重新排队
    Completed --> [*]
    Archived --> [*]
```

对照上面这张状态机，看懂 `asynq` 在 Redis 里的底层数据存储设计（所有任务详情 Payload 与元数据存在 `asynq:{queue}:t:<task_id>` 的 **Redis HASH** 中，而各状态队列只存轻量 `task_id`！其中 **`scheduled`（延迟队列）和 `retry`（重试队列）巧妙复用了 Redis `ZSET`（Sorted Set，有序集合）**——把“未来应该执行的 Unix 时间戳（秒）”设为 `score` 分数，后台协程每秒只需一条 `ZRANGEBYSCORE key -inf <当前时间戳>` 就能精准捞出所有到点任务，时间复杂度低至 `O(log N)`！）：

1. **防崩溃丢任务的核心秘密：Active + Lease（租约机制）**
   - 当 Worker 从 `pending` (`LIST`) 抢到一条任务时，Lua 脚本会**原子地**把 `task_id` 移入 `active` (`LIST`)，同时在 `lease` (`ZSET`) 里写入一条过期时间戳（默认当前时间 + 30 秒）。
   - 只要 Worker 进程还活着正在处理这个耗时 2 分钟的 PDF 切片，Worker 后台心跳协程就会定期给该任务的 Lease 续期；
   - 一旦 Worker 突然断电或被 `OOM Kill`，心跳中断，30 秒后 `lease` 过期——集群里其他健康 Worker 的 `recoverer` 巡检协程立刻发现这个孤儿任务，自动将其从 `active` 捞回 `pending` 重新调度！**哪怕进程瞬间暴毙，任务也绝不丢失！**

2. **加权优先级调度（Weighted Queues）vs 严格优先级（`StrictPriority`）**
   - 在 `AetherGate` 中，我们配置了 3 条队列：`critical: 6, default: 3, low: 1`（总权重 10）：
     - **默认加权轮询（`StrictPriority: false`）**：Worker 60% 的概率从 `critical` 拿任务、30% 从 `default` 拿、10% 从 `low` 拿。好处是**即使 VIP 客户突然灌入 1 万条高优任务，低优历史冷数据依然能拿到 10% 的算力慢慢推进，绝不会被彻底“饿死（Starvation）”**！
     - **严格优先级（`StrictPriority: true`）**：只要 `critical` 队列哪怕还剩 1 条任务，Worker 绝不看 `default` 和 `low` 一眼。仅适合对高优 SLA 极度敏感且高优流量可控的场景。

3. **任务防重（`asynq.Unique(ttl)`）的底层实现**
   - 前端用户上传 PDF 时连点 3 次“开始解析”按钮，如果不做防重，后端就会把同一文档连跑 3 次昂贵的 Embedding API！
   - 传了 `asynq.Unique(30 * time.Second)` 后，`asynq` 会基于 `(queue, task_type, payload)` 计算唯一指纹 Key，在入队 Lua 脚本里执行类似 `SET unique_key 1 NX EX 30`：若已存在，直接返回 **`asynq.ErrDuplicateTask`** 精准拦截！
   - **架构师细节提醒**：`Unique` 窗口只防“入队防重”，不替代 Worker 写库时的最终幂等！若任务执行耗时超过 30 秒且发生重试，写数据库切片表时仍需靠数据库唯一键或幂等覆盖（如先删旧切片再插入或按 `(doc_id, chunk_index)` Upsert）。

4. **分布式定时任务（`asynq.Scheduler`）**
   - 后端常有周期作业（如“每小时汇总租户 Token 账单”、“每天凌晨清理过期临时文件”）。用 `asynq.NewScheduler` 配标准 Cron 表达式（如 `"0 * * * *"`），它按计划把任务投递进普通队列，由多个 Worker 竞争消费——天然实现定时任务的高可用、重试与可观测。

---

### 3.3 拆透原生底层：Redis Streams 消费者组、PEL 与 `XAUTOCLAIM`

如果你想在零第三方框架依赖下（只用项目里已有的 `github.com/redis/go-redis/v9`）构建一套可靠的轻量异步队列，**Redis Streams** 是 Redis 5.0 专门借鉴 Kafka 思想打造的原生流结构。

理解 Redis Streams，只需抓住它最核心的一个设计——**PEL（Pending Entries List，待确认消息列表）**：

```mermaid
sequenceDiagram
    autonumber
    participant P as Producer (API)
    participant RS as Redis Stream<br/>(lab:streams:rag)
    participant PEL as 消费者组 PEL<br/>(已派发未 XACK 清单)
    participant W1 as Worker-1 (即将 OOM 崩溃)
    participant W2 as Worker-2 (健康节点)

    P->>RS: XADD (MAXLEN ~ 5000) 投递文档切片作业
    W1->>RS: XREADGROUP GROUP rag-group worker-1 STREAMS key ">"
    RS-->>W1: 返回消息 ID=1796912955133-0
    RS->>PEL: 自动登记该消息归属 worker-1，idle计时开始!

    Note over W1: 💥 Worker-1 处理到一半 OOM 崩溃，未能发送 XACK!

    Note over W2: 后台巡检定时扫描超过 MinIdle 的孤儿消息
    W2->>PEL: XAUTOCLAIM rag-group worker-2 minIdle=200ms
    PEL-->>W2: 转移所有权给 worker-2 并返回孤儿消息载荷!
    Note over W2: Worker-2 完成切片与向量化入库
    W2->>PEL: XACK rag-group 1796912955133-0
    Note over PEL: 消息移出 PEL，XPENDING 归零 (零丢单达成!)
```

**看懂关键命令细节**（完整可运行封装见 [internal/taskqueue/streams_queue.go](./labs/lab01-gorm-and-task-queue/internal/taskqueue/streams_queue.go)）：
- **`XADD ... MAXLEN ~ 5000`**：追加一条消息，同时用近似裁剪（`Approx: true`）把 Stream 长度维持在约 5,000 条左右，防止老消息无限堆积吃光 Redis 内存。
- **`XREADGROUP ... ">"`**：特殊符号 `">"` 表示“只拉取本消费者组内**从未分配给任何 Worker** 的新消息”；拉取成功的同时，Redis 自动把该消息 ID 写进该消费者的 **PEL**。
- **`XAUTOCLAIM`（Redis 6.2+）**：一条命令原子完成“查出 PEL 里闲置超过 `MinIdle` 的孤儿消息 + 将归属权转交给自己 + 返回消息内容”，比老版本手动组合 `XPENDING + XCLAIM` 简洁十倍！
- **`XACK`**：只有等业务真正安全落库后才调用，将消息从 PEL 彻底销账。

#### 三种基于 Redis 的异步方案微观对比

| 维度 | 裸 `LIST`（`RPUSH/BLPOP`） | 原生 `Redis Streams`（`go-redis/v9`） | **`asynq` 框架（推荐作业队列首选）** |
| :--- | :--- | :--- | :--- |
| **Worker 崩溃防丢** | ❌ 弹出即删，必然丢任务 | ✅ 靠 PEL + `XAUTOCLAIM` 兜底 | ✅ 靠 Active + Lease 租约自动恢复 |
| **延迟队列 / 退避重试** | ❌ 无 | ❌ 需自己外挂 `ZSET` 轮询实现 | ✅ 开箱即用（`ProcessIn` + 指数退避 + `SkipRetry`） |
| **多优先级防饿死** | ❌ 无 | ❌ 需自己维护多 Stream 调度 | ✅ 开箱即用（加权/严格优先级） |
| **死信归档与 Web 监控** | ❌ 无 | ❌ 需自己开发 | ✅ 内置 `Archived` + 官方 `asynqmon` Web UI |
| **一对多消费者组广播** | ❌ 无 | ✅ 原生支持多 Consumer Group | ❌ 单任务仅被一个 Worker 消费（纯作业模型） |
| **适用场景** | 仅限丢了完全无所谓的临时通知 | 极简自研轻量流、需要极少依赖或多组广播 | **绝大多数 Go 后台异步作业（邮件/报表/RAG 切片/Agent 执行）** |

---

### 3.4 完整可运行代码剖析：`asynq` 生产级 Worker 与原生 Redis Streams 抢救孤儿

#### 片段 A：`asynq` 入队防重、多优先级配置与“瞬时重试 vs 毒丸 `SkipRetry`”处理器
完整源码见 [internal/taskqueue/asynq_worker.go](./labs/lab01-gorm-and-task-queue/internal/taskqueue/asynq_worker.go#L70-L129) 与 [cmd/asynq-demo/main.go](./labs/lab01-gorm-and-task-queue/cmd/asynq-demo/main.go)：

```go
// 1. 生产者入队：指定优先级队列、最大重试次数，以及 30 秒防重窗口（防用户连点重复解析）
info, err := client.Enqueue(
	task,
	asynq.Queue("critical"),          // 投递到高优队列
	asynq.MaxRetry(3),                // 瞬时错误最多自动退避重试 3 次
	asynq.Unique(30*time.Second),     // 30 秒内相同任务重复入队直接返回 asynq.ErrDuplicateTask
)

// 2. Worker 服务端配置：加权优先级防饿死 + 并发度上限 + 优雅停机超时
srv := asynq.NewServer(asynq.RedisClientOpt{Addr: "localhost:6379"}, asynq.Config{
	Concurrency: 4, // 严格控制同时执行的任务数，保护下游 PG 连接池和 Embedding API 配额
	Queues: map[string]int{
		"critical": 6, // 60% 权重
		"default":  3, // 30% 权重
		"low":      1, // 10% 权重（保底，绝不饿死）
	},
	ShutdownTimeout: 5 * time.Second, // 收到退出信号后最多等待 5 秒让在途任务收尾
})

// 3. 处理器核心：严格区分“永久毒丸错误（SkipRetry）”与“瞬时抖动错误（允许退避重试）”
func (p *RAGIngestProcessor) ProcessTask(ctx context.Context, t *asynq.Task) error {
	var payload domain.RAGIngestPayload
	if err := json.Unmarshal(t.Payload(), &payload); err != nil {
		// 载荷 JSON 已损坏，重试 100 次也不可能成功 -> 包装 asynq.SkipRetry 直接进 Archive 死信！
		return fmt.Errorf("unmarshal payload: %v: %w", err, asynq.SkipRetry)
	}
	if err := payload.Validate(); errors.Is(err, domain.ErrPermanentPayload) {
		return fmt.Errorf("%v: %w", err, asynq.SkipRetry)
	}
	// 上游 429/503 等瞬时抖动：直接返回普通 error，交给 asynq 放入 retry ZSET 退避重试！
	if upstreamRateLimited {
		return fmt.Errorf("%w: embedding API 429", domain.ErrTransientUpstream)
	}
	// 执行 UTF-8 安全切片与落库（须保证幂等 + 监听 ctx.Done()）...
	return nil
}
```

#### 片段 B：原生 `go-redis/v9` Redis Streams 封装（带 `MAXLEN ~` 裁剪与 `XAUTOCLAIM` 孤儿接管）
完整源码见 [internal/taskqueue/streams_queue.go](./labs/lab01-gorm-and-task-queue/internal/taskqueue/streams_queue.go#L53-L145)：

```go
// 发布消息：必须配置 MaxLen + Approx: true（近似裁剪 ~），彻底杜绝 Stream 吃光 Redis 内存！
id, err := rdb.XAdd(ctx, &redis.XAddArgs{
	Stream: "lab:streams:rag",
	MaxLen: 10000,
	Approx: true,
	Values: map[string]any{"doc_id": payload.DocID, "payload": string(raw)},
}).Result()

// 后台巡检：用 XAUTOCLAIM 接管“被崩溃 Worker 领走超过 minIdle 仍未 XACK”的孤儿消息
reclaimed, _, err := rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
	Stream:   "lab:streams:rag",
	Group:    "rag-chunker-group",
	Consumer: "worker-2",
	MinIdle:  200 * time.Millisecond, // 生产通常设为单任务最大正常耗时 × 2（如 2 分钟）
	Start:    "0-0",
	Count:    10,
}).Result()
// 处理完成后显式 XACK 将其移出 PEL
_ = rdb.XAck(ctx, "lab:streams:rag", "rag-chunker-group", msgID).Err()
```

**Windows PowerShell 一键跑通离线单测（无需启动 Redis）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue
go test -v -race -run TestUnit ./internal/taskqueue
```

---

## 4. 高发踩坑与反模式（Redis 异步作业队列 5 大血坑）

### 坑 1：把几十 MB 的原始文件/图片/PDF 直接塞进任务 Payload！
- **❌ 错误写法**：用户上传了一份 30MB PDF，API 直接把 `[]byte` Base64 编码塞进 `asynq.NewTask("rag:ingest", hugeJSON)` 丢进 Redis。
  - **灾难后果**：Redis 是单线程内存数据库！写入/读取一个 30MB 的大 Key 会瞬间卡死 Redis 主线程数十毫秒，拖慢整个系统所有缓存与限流请求，并发上传 20 份文件直接把 384MB 内存打爆 OOM！
- **✅ 正确写法（Claim-Check 提货单模式）**：
  - API 收到文件后先流式写入**对象存储（S3 / MinIO / 本地存储卷）**并在 PostgreSQL 建一条状态为 `PENDING` 的 `documents` 记录；
  - 放进 Redis 任务载荷的永远只是 **< 1 KB 的轻量“提货单”**（`{"doc_id": "doc-101", "tenant_id": 1, "object_key": "s3://bucket/doc-101.pdf"}`）！

### 坑 2：把作业队列塞进 `allkeys-lru` 缓存 Redis 里（任务被当冷缓存默默删掉！）
- **❌ 错误配置**：直接复用公司用来存页面缓存的 Redis，且其淘汰策略为 `maxmemory-policy allkeys-lru` 或关闭了持久化。
  - **灾难后果**：缓存流量一上涨内存到上限，Redis 会把你排队中的 `asynq:{default}:pending` 整条队列 Key 当作“不常访问的键”**直接静默驱逐删除**，或者 Redis 重启后所有未执行任务灰飞烟灭！
- **✅ 正确配置（对照我们的 [infra/docker-compose.yml](../../infra/docker-compose.yml#L76-L83)）**：
  - 本机学习环境已在 `gx-redis` 开启 **`--appendonly yes`**（AOF 持久化）和 **`--maxmemory-policy volatile-lru`**（仅淘汰带 TTL 的普通缓存键，保护无 TTL 的队列/锁键）；
  - **真实生产环境铁律**：作业队列必须与普通业务缓存**物理隔离**——给作业队列部署独立 Redis 实例，配置 **`--maxmemory-policy noeviction`**（宁可报错拒绝新入队，绝不默默删掉已有任务！）+ **`appendonly yes` + `appendfsync everysec`**！

### 坑 3：不区分“瞬时故障”和“永久毒丸”，白白耗尽重试与并发槽位
- **❌ 错误写法**：JSON 解析失败、文档 ID 在数据库里根本不存在、PDF 文件头损坏，Handler 依然直接 `return err`。结果 `asynq` 傻傻重试 25 次，占满日志告警和 Worker 协程！
- **✅ 正确写法**（见 [asynq_worker.go](./labs/lab01-gorm-and-task-queue/internal/taskqueue/asynq_worker.go#L70-L87)）：
  - **永久性错误**（反序列化失败、参数非法、文件损坏）→ 用 **`fmt.Errorf("...: %w", asynq.SkipRetry)`** 包装，跳过后续所有重试，一步直达 `Archived` 死信归档等待人工介入！
  - **瞬时可恢复错误**（上游 LLM/Embedding API `429 Rate Limit`、`503`、网络超时）→ 返回普通 `error`，放心地交给 `asynq` 按指数退避自动重试！

### 坑 4：Redis Streams 忘记设置 `MAXLEN ~ N` 裁剪，撑爆内存
- **❌ 错误写法**：`rdb.XAdd(ctx, &redis.XAddArgs{Stream: "rag:stream", Values: ...})` —— 不填 `MaxLen`！
  - **灾难后果**：哪怕消息全部被 `XACK` 确认完毕，**`XACK` 只会把它从 PEL 移除，并不会从 Stream 本体删除！** 跑一个月后 Stream 积累几千万条历史记录，直接打爆 Redis 内存！
- **✅ 正确写法**：每次 `XADD` 都必须带 **`MaxLen: 10000, Approx: true`**（近似裁剪 `~`，性能极佳且内存永远有界）！

### 坑 5：Worker 处理器非幂等 & 无视 `ctx.Done()`
- **❌ 错误思维**：“我用的是 `asynq` / Redis Streams，一个任务只会被执行一次吧？”
  - **真相**：只要存在网络超时、Lease 过期、进程崩溃后 `XAUTOCLAIM` 接管，**任何分布式队列能保证的底线都是至少一次（At-Least-Once）**！同一个 `doc_id` 的切片任务完全可能被执行两次。
- **✅ 正确写法**：
  - 每次执行前先查文档状态（若已是 `READY` 则直接返回 `nil` 跳过），或在写入切片表时在数据库事务内先清理旧切片再插入 / 使用 `(doc_id, chunk_index)` 唯一约束 `ON CONFLICT DO UPDATE`；
  - 在长循环（如逐批调 Embedding API）中每次迭代检查 `select { case <-ctx.Done(): return ctx.Err(); default: }`，确保任务超时或优雅停机时立刻收尾释放资源！

---

## 5. 架构师级选型总决战：Redis 任务队列 vs Redpanda / Kafka

现在，你已经亲手在项目二 `FlashFlow` 里深度实战过 **Redpanda（Kafka 协议）**，又在本篇吃透了 **Redis 作业队列（`asynq` / Streams）**。下面这张 **12 维度架构选型对照表**，是区分“只会用工具的程序员”与“能拍板架构选型的资深架构师”的试金石：

### 5.1 12 维度架构选型全景矩阵

| 架构维度 | Redis 异步作业队列（`asynq` / Streams） | Redpanda / Apache Kafka（分布式事件流） |
| :--- | :--- | :--- |
| **1. 核心心智模型** | **Task / Command（干一件活）**：单任务分派、抢单执行、做完销单 | **Event / Fact（发一条事实广播）**：追加日志、多方订阅、保留历史 |
| **2. 消费模式** | **点对点竞争消费**（一个任务只由 1 个 Worker 执行） | **多消费者组广播（Pub/Sub）**（1 条事件同时被订单/短信/风控/数仓各自独立消费） |
| **3. 延迟任务与定时调度** | **原生极强**：任意秒级/天级延迟（`ZSET`）+ Cron 定时 | **极弱**：原生无任意延迟队列，强行实现需要建多级延迟 Topic 非常笨重 |
| **4. 优先级插队** | **原生极强**：加权/严格多优先级队列，防饥饿 | **极弱**：Partition 内严格 FIFO，不支持单条消息插队 |
| **5. 失败重试粒度** | **单任务独立退避重试**，绝不阻塞同队列其他任务！ | **分区级阻塞风险**：单条失败若原地重试会卡死整个分区后续消息，必须拆重试 Topic + DLQ |
| **6. 单任务追踪与取消** | **极强**：按 `TaskID` 查状态（Pending/Active/Retry/Archived）、直接取消或重跑单个任务 | **弱**：面向流 Offset，难以单独撤回或查询某一条消息的处理生命周期 |
| **7. 吞吐量与存储上限** | 万级 ~ 十万级 OPS；**受限于 Redis 内存大小**（通常 GB 级） | **百万级 OPS；磁盘顺序写，容量可达数十 TB** |
| **8. 严格局部顺序性** | **弱**（并发多 Worker 抢单 + 重试会打乱顺序） | **极强**（相同 `Key` 落同一 Partition，单分区严格 FIFO 有序） |
| **9. 历史消息回溯重放** | ❌ 做完即删（或仅短暂保留元数据） | ✅ **杀手锏**：保留 7~30 天，新下游或修复 Bug 后可随时重置 Offset 全量重放 |
| **10. 持久化与零丢失等级** | 中高（AOF `everysec` 极端宕机最多丢 1 秒数据；需配 `noeviction`） | **极高**（多副本 Raft / **ISR（In-Sync Replicas，同步副本集，多台机器确认落盘才算写成功）**，金融/交易级耐久度） |
| **11. 运维与基础设施成本** | **极低**（几乎所有后端本来就有 Redis，零新中间件） | 中高（集群维护、分区规划、Rebalance 调优、磁盘监控） |
| **12. 典型最佳场景** | RAG 文档切片/向量化、Agent 异步步骤、发邮件/导出报表、Webhook 退避重试、延迟关单 | 高并发秒杀削峰、跨微服务领域事件解耦、资金/订单变更日志（**CDC，Change Data Capture，变更数据捕获，如监听数据库日志流实时同步变更**）、点击流/审计日志聚合 |

---

### 5.2 真实双项目复盘 ADR：为什么 `FlashFlow` 用 Redpanda，而 `AetherGate` 用 Redis 作业队列？

把两套架构放在同一个天平上复盘，决策依据一目了然：

1. **为什么项目二 `FlashFlow`（秒杀订单系统）必须选 Redpanda（Kafka）+ Transactional Outbox？**
   - **峰值冲击与持久化底线**：秒杀洪峰瞬间灌入上万笔交易单，每一笔都关联真金白银和库存扣减，**零丢单**是硬底线，需要磁盘持久日志 + Outbox 事务表保证最终一致；
   - **严格局部顺序性**：同一笔订单的 `CREATED → PAID → CANCELLED` 必须按 `Key = order_id` 落入同一分区保序；
   - **天然多下游扩展**：下单事件不仅驱动库存服务（gRPC 核销），未来还要无侵入接入短信、积分、风控、BI 数仓，Kafka 多 Consumer Group 是天生绝配。

2. **为什么项目三 `AetherGate`（AI 网关 + RAG + Agent 底座）优先选 Redis 作业队列（`asynq`）？**
   - **纯作业调度特征**：用户上传一份知识库文档（RAG 入库）或发起一次多步 Agent 运行，本质是**“耗时 5 秒 ~ 3 分钟的后台重任务”**，只需要一个 Worker 认领执行即可，不需要 5 个微服务同时广播消费；
   - **强依赖优先级与独立退避重试**：付费 VIP 租户的实时 Agent 步进（`critical`）必须优先于后台批量导入冷文档（`low`）；某个租户调用外部 Embedding API 遇到 `429 Rate Limit` 时，**只应把该租户的单条任务延迟 10 秒重试，绝不能卡住其他租户的文档入库**——这正是 Kafka 分区顺序消费的痛点，却是 `asynq` 的绝对主场！
   - **收敛全栈复杂度（Just Use Postgres + Redis）**：项目三已经用 `PostgreSQL (pgvector)` 统一关系数据与向量检索，用 `Redis` 统一 RPM/TPM 限流与作业队列——整个生产级 AI 后端仅需 **2 个核心有状态中间件**，32GB 宿主机与中小团队运维成本直降 60%！

---

### 5.3 架构师选型决策树与演进触发红线

```mermaid
flowchart TD
    Start["需要异步处理：选 Redis 任务队列还是 Redpanda/Kafka？"] --> Q1{"是否需要多个独立业务系统/服务<br/>同时订阅同一份数据，或需要历史回溯重放?"}
    Q1 -- "是 (事件驱动 / 广播 / 数仓)" --> Kafka["✅ 必选 Redpanda / Kafka<br/>(配合 Transactional Outbox 保一致)"]
    Q1 -- "否 (单消费后台任务)" --> Q2{"是否要求百万级吞吐、TB 级洪峰堆积<br/>或同一实体的严格顺序消费?"}
    Q2 -- "是 (如秒杀削峰 / 订单状态流)" --> Kafka
    Q2 -- "否" --> Q3{"是否强依赖延迟执行、单任务独立退避重试、<br/>多级优先级插队或按 TaskID 追踪/取消?"}
    Q3 -- "是 (如 RAG 切片 / Webhook / 报表 / Agent)" --> Asynq["✅ 首选 Redis 异步作业队列 (asynq)<br/>(独立 Redis 实例 + AOF + noeviction)"]
    Q3 -- "否 (极简轻流且零框架依赖)" --> Streams["✅ 可选原生 Redis Streams<br/>(配 MAXLEN ~ 与 XAUTOCLAIM 巡检)"]

    style Kafka fill:#e8f0fe,stroke:#1967d2
    style Asynq fill:#e6f4ea,stroke:#1e8e3e
    style Streams fill:#fef7e0,stroke:#f9ab00
```

> **何时必须推翻 Redis 作业队列并向上演进？（架构师必写的 Revisit Triggers）**：
> 1. **业务裂变出现多方订阅**：当文档入库完成后，除了切片落库外，突然又新增了合规审计系统、搜索推荐系统、计费分析系统都需要实时感知“文档已入库”事件 → **引入 Redpanda/Kafka 专门承载领域事件，与作业队列各司其职**；
> 2. **内存成为瓶颈或要求金融级强持久**：任务积压体积动辄超过数 GB，或无法接受 Redis AOF `everysec` 极端断电丢 1 秒数据的风险 → 迁移至 **Kafka** 或 **基于 PostgreSQL `FOR UPDATE SKIP LOCKED`（行锁自动跳过已被其他 Worker 锁住的任务行，实现无阻塞并发抢单）的持久化队列（如 Go 生态的 `River`）**；
> 3. **任务演变为跨天/多分支/需人工审批的长周期编排**：简单的线性步骤重试已不够用 → 升级到专用持久化工作流引擎（如 **Temporal**）。

---

### 5.4 AI 生成任务队列代码审查哨兵（5 条必查红线）

当你让 AI 编写基于 `asynq` 或 Redis Streams 的 Go Worker 代码时，重点审计以下 5 点：

1. **Payload 体积检查**：AI 是否顺手把整篇大文本/文件内容/图片字节数组直接放进了任务 JSON？必须改成传 `doc_id` / `object_key`！
2. **错误分级检查**：AI 是否把所有 `err` 一视同仁返回给 `asynq`？必须把 JSON 解析失败、记录不存在、参数非法包装上 **`asynq.SkipRetry`**，避免毒丸任务无限空转！
3. **Redis Streams `MaxLen` 与 `XAUTOCLAIM` 检查**：AI 写 Redis Streams Demo 时 **95% 只写 `XADD` + `XREADGROUP` + `XACK`**，既不传 `MaxLen`（必 OOM），也不写 `XAUTOCLAIM` 孤儿恢复（Worker 一挂消息永久卡死在 PEL 里）！
4. **并发度与优雅停机检查**：`asynq.Config` 是否显式配置了合理的 `Concurrency`（防止 100 个并发同时打爆下游 PostgreSQL 连接池或 Embedding 限流）与 `ShutdownTimeout`，且 `main.go` 监听了 `SIGINT/SIGTERM` 调用 `srv.Shutdown()`？
5. **幂等与超时保护检查**：入队时是否设置了 `asynq.Timeout(...)` 防止僵尸任务永远占着 Worker？Handler 内部写库是否幂等，是否监听了 `ctx.Done()`？

---

## 6. 动手实验（Hands-on）：双引擎实战验证 `asynq` 与 Redis Streams

本篇全部代码位于 [Mini-Lab 1](./labs/lab01-gorm-and-task-queue/README.md)。请打开 Windows PowerShell，确认 `infra/` 的 `gx-redis`（`:6379`）已启动后，依次运行以下两个实验：

```powershell
# 1. 确保本机 Docker Redis 7 已启动
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 2. 进入实验目录，先运行离线单元测试与 Redis 集成测试（带 -race）
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue
$env:REQUIRE_DOCKER="1"
go test -v -race -count=1 ./internal/taskqueue
Remove-Item Env:REQUIRE_DOCKER

# 3. 实验 1B：运行 asynq 多优先级 + 防重 + 瞬时失败自动重试 + 毒丸 SkipRetry 归档
go run ./cmd/asynq-demo

# 4. 实验 1C：运行 Redis Streams 崩溃模拟 + PEL 观测 + XAUTOCLAIM 孤儿抢救闭环
go run ./cmd/streams-demo
```

**验收标准**：
- `asynq-demo` 输出中亲眼看到：重复入队触发 `ErrDuplicateTask`；`doc-flaky-002` 前 2 次失败自动重排并在第 3 次切片成功；`doc-poison-003` 直接进入 `low` 队列 `Archived(死信)=1`；最终优雅停机退出。
- `streams-demo` 输出中亲眼看到：`worker-1` 不调用 `XACK` 崩溃后 `XPENDING = 1`，`worker-2` 调用 `XAUTOCLAIM` 抢救孤儿任务并 `XACK` 后 `XPENDING = 0`！

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理对比题**：假设你用 Redpanda/Kafka 来处理“客户上传 50 页 PDF 做 RAG 切片并调用第三方 Embedding API”。如果某一个租户的 API Key 触发了上游 `429 Rate Limit`，需要 60 秒后再重试，为什么在 Kafka 里做这件事会非常别扭，而在 `asynq` 里却天然顺滑？
2. **故障排障题**：运维同事把你刚上线的 `asynq` 异步任务队列接入了公司共用的 Redis 缓存集群（配置了 `maxmemory-policy allkeys-lru`）。大促当晚，没有任何报错日志，但客户投诉“今天上传的 200 份文档一直卡在解析中，后台 Worker 也根本没收到任何任务”。请还原故障链并给出彻底的架构修复方案。
3. **综合架构选型题**：某 AI SaaS 产品需要建设以下 3 个异步能力：① 用户发送聊天消息后，把每次请求的 Token 消耗明细同时送给**计费入账服务、实时风控告警服务、离线 BI 数仓**；② 用户上传 20MB 知识库手册，后台异步切片+向量化，支持按会员等级优先处理且失败指数退避；③ 用户提交一个“给 10,000 个老客户发个性化营销邮件”的定时批量作业（明早 9 点触发）。请分别给出选型方案并说明理由。

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - Kafka 的核心模型是**分区内按 Offset 严格顺序推进的日志**。如果消费者在 Partition 0 的 Offset 100 处遇到 `429` 原地 `time.Sleep(60s)` 等待重试，**会导致整个 Partition 0 后面 Offset 101、102... 属于其他无辜租户的所有文档全部被活活堵死 60 秒（队头阻塞，Head-of-Line Blocking）**！如果为了不阻塞而提交 Offset 再转发到延迟重试 Topic，又不得不维护多级延迟 Topic、消费端二次转发和死信路由，架构复杂度暴涨。
   - 而在 `asynq` 中，每个任务是**彼此独立的个体**：遇到 `429` 返回普通 `error` 后，Redis Lua 脚本瞬间把该任务单独挪入 `retry` (`ZSET`, score = `now + 60s`)，Worker 毫秒级转身去处理下一条其他租户的正常文档，**零队头阻塞**！

2. **参考思路 2**：
   - **根因还原**：大促期间缓存写入暴涨，共用 Redis 触发了 `maxmemory` 上限；由于淘汰策略是 `allkeys-lru`（不管有没有设置 TTL，所有 Key 都参与淘汰），而 `asynq` 队列键刚入队还没被密集读取，直接被 Redis LRU 算法当作“冷 Key”**整体静默驱逐删除**！因为是 Redis 内存驱逐而非代码报错，所以应用日志一片寂静，任务却永远消失了。
   - **彻底修复**：① 物理隔离——为作业队列分配独立 Redis 实例（严禁与热点业务缓存混部）；② 淘汰策略强制改为 **`maxmemory-policy noeviction`** 并开启 **`appendonly yes`（AOF）**；③ 为关键文档表配一条兜底对账巡检（例如 PostgreSQL 里超过 30 分钟仍处于 `PENDING` 状态的文档自动重新补偿入队——**永远把关系数据库状态作为最终真相源，队列只是加速调度通道！**）。

3. **参考思路 3**：
   - **场景 ①（Token 消耗明细 → 计费 + 风控 + 数仓 3 个下游）**：**必选 Redpanda / Kafka**！典型的一对多领域事件广播（3 个独立 Consumer Group 互不影响），且支持保留数天历史数据供新数仓/风控规则回溯重放。
   - **场景 ②（20MB RAG 文档异步切片 + 会员优先 + 退避重试）**：**首选 Redis 作业队列（`asynq`）**！先将 20MB 文件落对象存储（Claim-Check 模式，载荷只传 `doc_id` + `object_key`），利用 `asynq` 的加权优先级队列（`critical`/`default`/`low`）、`Unique` 防重与单任务独立指数退避完美解决。
   - **场景 ③（明早 9 点定时群发 10,000 封邮件）**：**首选 Redis 作业队列（`asynq`）**！利用 `asynq.ProcessAt(tomorrow9AM)` 延迟调度一个父任务，父任务到点后按批次（如每批 100 封）扇出子任务进入 `low` 队列，由配置了限速与 `Concurrency` 上限的 Worker 平稳匀速发送，并针对 SMTP 瞬时失败自动退避重试！

</details>
