# ADR-002：为什么在 `AetherGate` 选择 Redis 异步作业队列而非直接复用 Redpanda（Kafka）？

- **状态**：已采纳（Accepted）
- **所属项目**：`03-aethergate`（同时对比 `02-flashflow` V2）
- **关联阶段**：Stage 4A & Stage 4B（异步作业队列 vs 事件流选型）

---

## 1. 背景与约束（Context）

在完成项目二 `02-flashflow` V2 后，仓库的 `infra/` 底座已经内置了 100% 兼容 Kafka 协议的 **Redpanda + Redpanda Console**。于是进入项目三 `AetherGate` 阶段 B 时，一个极自然的架构问题摆在面前：

> **“我们本地已经有 Redpanda 了，为什么不把 RAG 文档切片入库任务和 Agent 异步工作流任务也直接发进 Redpanda，反而要基于 Redis 7 构建异步作业队列（Redis Streams / `asynq`）？”**

先剖析 `AetherGate` 阶段 B 这两类异步任务的本质业务特征：
1. **RAG 离线文档入库（`rag:ingest`）**：单条任务耗时 **2 ~ 30 秒**（切片 + 批量调用外部 Embedding API），属于典型的 **“指派给任意一个空闲 Worker 干完即销单的后台重活”**；重复上传必须防重（`UniqueKey`），调用上游 429 限流时需要 **单条任务独立退避重试**，失败耗尽后需单独转入死信队列，**绝不能阻塞队列后面其他正常文档的处理**。
2. **Agent 异步工作流（`agent:run`）**：单条任务耗时 **5 秒 ~ 3 分钟**（多轮 LLM 推理 + 外部工具调用），属于交互式高优任务——当后台正排队处理 500 篇低优 RAG 批量导入文档时，新提交的 Agent 运行必须能够 **按权重插队（`critical` 优先于 `default`/`low`）**；且一旦某个 Worker 进程 `OOMKill` 崩溃，该任务必须快速被健康 Worker 捞回并断点续跑。
3. **单一消费者语义**：无论是文档切片还是 Agent 执行，都不需要“同时广播给 4 个下游业务部门各自独立消费”，也不需要“保留 7 天全量日志供数仓倒带重放”。

---

## 2. 备选方案对比（Options Considered）

| 对比维度 | 方案 A（推荐）：Redis 异步作业队列（本项目采用 `go-redis` Streams + PEL + `XAUTOCLAIM` + 优先级流；生产同等范式亦可选 `asynq`） | 方案 B：复用 Redpanda / Kafka 事件流 | 方案 C：裸 Redis `RPUSH` + `BLPOP` | 方案 D：引入重型工作流引擎（Temporal） |
| :--- | :--- | :--- | :--- | :--- |
| **核心抽象语义** | **作业队列（Task Queue）**：指令派发、抢单执行、完成后销单 | **事件流（Event Stream）**：不可变业务事实广播、多消费者组独立 Offset 订阅 | 破坏性简单列表（无确认机制） | 分布式确定性事件溯源工作流引擎 |
| **长耗时任务（30s~3min）适配度** | **极佳**：按消息粒度 `XACK` + `PEL`/`Lease`，单条慢任务绝不拖累同分区其他任务 | **较差（存在重平衡与 Head-of-Line 阻塞坑）**：单条消费超 `max.poll.interval.ms` 会触发全组 Rebalance；分区内 Offset 顺序提交，1 条重试会卡住整条分区 | **极差**：Worker 刚弹出就崩溃会导致任务永久蒸发 | **极佳**（原生支持运行数周的休眠/人工审批流） |
| **多优先级插队（Agent > RAG）** | **原生轻松支持**：3 条优先级流（`critical:3, default:2, low:1`）加权轮询，高优秒响应且低优不饿死 | **困难**：Kafka 原生无优先级概念，需建多个 Topic 并自写复杂跨 Topic 速率协调器 | 需自写多键轮询且无可靠性 | 支持多 Task Queue 路由 |
| **单条失败退避重试与防重** | **简单清晰**：单条任务独立 `Attempt++` 退避重入队 + `SET NX EX` 防重 + 独立 DLQ 流 | 需额外建多级 Retry Topic（`retry-5s` / `retry-30s`）+ DLQ Topic，运维复杂度高 | 完全不支持 | 原生内置完善重试策略 |
| **基础设施与资源开销** | **极低**：直接复用 `AetherGate` 限流已必需的 **Redis 7**（0 新增中间件容器！） | 中等：需额外启动 Redpanda（1GB 内存）+ 运维 Topic/Partition 规划 | 极低，但生产不可用 | **高**：需额外部署 Temporal Server + Cassandra/PG 独立库 + 陡峭学习曲线 |

---

## 3. 最终决策（Decision）

我们决定在 `AetherGate` 采用 **方案 A：基于 Redis 7 构建轻量级可靠异步作业队列**（具体实现见 [`internal/queue/redis_streams.go`](../../internal/queue/redis_streams.go) 与离线等价实现 [`internal/queue/memory_queue.go`](../../internal/queue/memory_queue.go)），核心依据如下：

1. **回归第一性原理：作业队列 ≠ 事件流**：
   - 项目二 `FlashFlow` 的 `order.created` 是“不可变业务事实”，需要同时触发库存核销、通知、风控与对账重放，因此必须选 **Redpanda/Kafka**；
   - 项目三 `AetherGate` 的 `rag:ingest` 和 `agent:run` 是“点对点后台重活指令”，核心诉求是 **优先级插队、长耗时单条隔离、防重、退避重试与崩溃捞回**，这是 **Redis 异步作业队列** 的绝对主场！
2. **零新增依赖与架构收敛**：`AetherGate` 的网关限流层本就强依赖 Redis 7（并已在 [`infra/docker-compose.yml`](../../../../infra/docker-compose.yml) 配置 `--appendonly yes` AOF 持久化与 `--maxmemory-policy volatile-lru` 保护队列键不被淘汰），复用 Redis Streams + Redis Pub/Sub（SSE 实时唤醒）让整个 `AetherGate` 仅靠 **`PostgreSQL 16 + Redis 7`** 两件套即可运行完整生产栈！
3. **为什么选择 Redis Streams（而非裸 `BLPOP`，也对比了 `asynq`）**：
   - 坚决淘汰裸 `RPUSH/BLPOP`（破坏性弹出，崩溃必丢任务）；
   - 通过 `XGROUP CREATE MKSTREAM` + `XREADGROUP` + **PEL（Pending Entries List，待确认列表）** + 后台 **`XAUTOCLAIM`** 捞回 + 加权 3 级优先级流（`critical`/`default`/`low`）+ `SET NX EX` 防重 + 死信流 `aethergate:q:dlq`，在零额外第三方框架黑盒下，让学习者 100% 透视工业级任务队列的底层工作原理；
   - 同时我们在领域层抽象了极简 [`domain.TaskQueue`](../../internal/domain/queue.go) 接口——在真实生产中若团队需要开箱即用的 Web 监控面板（`asynqmon`）与定时 Cron 调度，可以无缝替换为我们在 [Stage 4A 教程 02](../../../../docs/04-ai-era-architecture/02-task-queue-vs-event-stream.md) 中演练过的 **`github.com/hibiken/asynq`**！

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - 彻底消除了长耗时 RAG/Agent 任务阻塞 HTTP 接口（上传/提交秒回 `202 Accepted`）以及 Kafka 分区重平衡/队头阻塞问题；
  - `critical`（Agent）与 `default`（RAG）加权调度，保证大批量灌入知识库文档时交互式 Agent 依然毫秒级响应；
  - Worker 崩溃/停机时任务留在 Redis PEL + PostgreSQL 过期租约双保险中，零任务丢失。
- **接受的代价与缓解措施**：
  - **代价 1**：Redis 是内存型引擎，不适合长期留存海量历史任务（如 7 天 TB 级事件）；**缓解**：`XAdd` 配置 `MaxLen: 100_000 (Approx: true)` 严格封顶队列内存，所有业务真相（文档、切片、Agent 状态机步骤与计费账本）均持久化在 PostgreSQL 中，Redis 仅承载瞬时调度队列。
  - **代价 2**：缺少像 Redpanda Console 那样现成的独立 UI；**缓解**：通过 `GET /api/v1/admin/queue/stats` 与 Prometheus 指标 `aethergate_worker_tasks_total` 暴露各优先级队列深度、PEL 积压与 DLQ 死信告警。
- **何时推翻本决策（架构演进红线）**：
  1. **引入 Redpanda/Kafka 的触发条件**：当 `AetherGate` 演进为集团级 AI 中台，要求把每一笔 `llm.usage.recorded` 账单流同时广播给 **财务清结算、安全审计、实时风控大盘、离线数据湖** 等 $\ge 3$ 个独立下游系统，或日均事件量超过 **1,000 万条/天** 且要求 7 天历史重放时，应对**计费/审计事件流**单独引入 Redpanda（而 RAG/Agent 作业队列仍保留 Redis 队列，实现“事件流 + 作业队列”双剑合璧！）；
  2. **引入 Temporal 的触发条件**：当 Agent 业务演进为包含 **人工审批挂起数天（Human-in-the-Loop）**、复杂子工作流编排（DAG/Saga 跨 10+ 微服务补偿）时，应将自研 Go 状态机迁移至 Temporal。
