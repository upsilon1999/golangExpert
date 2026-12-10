# 03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费

> **所属阶段**：Stage 4B（上）— AI Native 后端基础设施与 LLM 统一网关  
> **建议学习时长**：4.5 ~ 6 小时  
> **前置阅读**：
> - [02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型](./02-task-queue-vs-event-stream.md)
> - [01 — `net/http` 底层原理、连接池复用与优雅停机](../02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md)
> - [08 — `context.Context` 树形取消与防 Goroutine 泄漏](../01-go-internals/08-context-propagation-and-lifecycle.md)
> - [04a — 高可用稳定性工程：限流、熔断、`singleflight` 与退避重试](../03-distributed-arch/04a-resilience-patterns.md)  
> **下一篇**：[04a — 企业级 RAG 流水线、Embedding 向量直觉与 `pgvector` RRF 混合检索](./04a-rag-and-pgvector-hybrid-search.md)  
> **配套实验**：[Mini-Lab 2 — LLM Gateway 流式背压/断连止损/TPM 限流与 `pgvector` RRF 混合检索实战](./labs/lab02-llm-gateway-and-rag/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从安全、成本、可靠性与可观测性四个维度讲清：**为什么企业级 AI 应用必须引入独立的 LLM Gateway（大模型统一网关）**，而不是让前端或业务服务直接硬编码调 OpenAI / DeepSeek SDK。
- [ ] 能够彻底吃透 **SSE（Server-Sent Events）底层传输协议**，并用 Go `http.ResponseController`（`http.Flusher`）+ `bufio.Reader` 写出**零缓冲、无 64KB 截断隐患、具备 TCP 级背压保护**的流式转发代理。
- [ ] 能够通过 `r.Context()` 级联传播实现**客户端断连秒级上游取消止损**，并处理“中途取消时既要立刻停掉上游推理，又要对已吐出 Token 准确计费防白嫖”的边界场景。
- [ ] 能够设计并实现**多上游权重路由与首字节前自动降级（Fallback）**，准确区分哪些状态码（`429`/`5xx`/TTFT 超时）可以切换备胎、哪些错误（`400`/`401`/已吐出首字节）严禁盲目重试。
- [ ] 能够使用 **Redis Lua 原子脚本** 实现 **RPM + TPM 两阶段限流（预估预扣 Reserve + 流后回补 Reconcile）**，并构建基于有界 Channel + 整数 `MicroUSD` 的**非阻塞异步计费账本**。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：做过前端的同学对大模型“打字机效果”早已熟得不能再熟——在浏览器里用 `fetch()` 拿到 `response.body.getReader()`，或者用 `EventSource` 一块块拼字符串。  
> **但切换到 Go 后端写 LLM Gateway 时，你不再是“张嘴等投喂的消费者”，而是站在“上游大模型水库”和“下游成千上万慢速手机用户”之间的中转水泵站**：
> - 上游可能 1 秒吐出 100 个 Token，下游地铁里的手机 1 秒只能收 5 个 Token——如果水泵站一股脑全缓存进内存，100 个并发用户就能把你的服务器内存撑爆 **OOM（Out Of Memory，内存溢出）**；
> - 下游用户看了一半觉得不对劲，直接点“停止生成”或关掉网页——如果水泵站没把“关闸信号”立刻传给上游水库，上游会继续傻傻生成剩下 4000 个 Token，**你的公司信用卡照单全扣**！

| 核心维度 | 前端 TS / Node.js 习惯思维 | Python FastAPI / LangChain 思维 | Go LLM Gateway 生产架构心智 |
| :--- | :--- | :--- | :--- |
| **流式消费 vs 流式代理** | `for await (const chunk of stream)` 消费单条流，很少关心 TCP 发送缓冲区满不满 | `StreamingResponse(async_generator())` 依赖事件循环调度，遇到同步解析/DB 容易卡死整条 Worker 线程 | **一连接一轻量 Goroutine + `http.ResponseController.Flush()`**：借助操作系统 TCP 窗口自然形成零拷贝风格背压，单机轻松扛数万并发长流 |
| **断连取消信号** | 前端点击按钮调用 `AbortController.abort()` 取消 `fetch` | 往往需要手动轮询 `await request.is_disconnected()`，极易遗漏 | **原生树形传播**：把 `r.Context()` 直接传进上游 `http.NewRequestWithContext`，下游 TCP 断开 → Go 自动取消上游连接！ |
| **超时控制** | `fetch` 给一个总超时 `timeout: 30000` | `httpx.AsyncClient(timeout=30)` 常见一刀切 | **严禁给 `http.Client.Timeout` 设 30 秒总超时！** 一次深度推理流可能跑 90 秒；必须拆分为 **TTFT 首字响应头超时（如 10s）+ 单帧静默超时** |
| **限流单位** | 常见按接口 QPS / RPM（每分钟请求数）限流 | 同样常按请求次数限流 | **必须 RPM + TPM（每分钟 Token 数）双维度限流**，且流式调用前不知道最终输出多少 Token，必须用 **预扣 + 流后回补** 两阶段协议 |
| **流结束后写账单** | 请求完成后 `await db.insert()` | `BackgroundTasks`（进程重启即丢内存任务） | **独立 Context 回补 Redis + 有界 Channel / 异步队列落 PostgreSQL + 优雅停机排空**，绝不拿已取消的 `r.Context()` 写库，绝不用 `float64` 算钱 |

---

## 3. 核心原理深度剖析

### 3.1 为什么企业级 AI 后端绝不能直连 OpenAI SDK？（先看痛点）

很多刚接触 AI 开发的团队，早期架构都是“前端直连大模型”或“每个业务服务自己 `import openai` 填一把 API Key”。只要用户量一超过 50 人，以下 5 个灾难就会接踵而至：

1. **成本黑洞与无法按租户限流**：一个恶意用户或失控的脚本循环发送 10 万字长文档，一夜刷爆 \$5,000 账单；传统 API 网关（如 Nginx）只认请求次数（RPM），根本看不懂 JSON 里的 Token 数量（TPM）。
2. **供应商锁死与单点暴雷**：OpenAI / DeepSeek 高峰期经常突发 `HTTP 429 Too Many Requests` 或 `503 Service Unavailable`。如果业务代码写死了单一模型厂商，上游一抖动全站 AI 功能直接瘫痪。
3. **API Key 满天飞与合规审计缺失**：10 个微服务各自保存明文主 Key，员工离职或日志误打印一次 `Authorization` 头就会导致密钥泄漏；同时无法审计“哪个部门、哪个用户、在几点调了什么模型、花了多少钱”。
4. **首字延迟（TTFT）与吐字速度（TPOT）全黑盒**：用户抱怨“AI 变卡了”，你完全不知道是上游模型慢了（**TTFT，Time To First Token，首字响应时间**飙升）、吐字慢了（**TPOT，Time Per Output Token，每输出一个 Token 的平均耗时**变长），还是自己网关/代理缓冲卡住了！
5. **流式协议不统一**：OpenAI、Anthropic Claude、Google Gemini、本地 Ollama 的请求字段和流式格式各有差异。

**架构解法**：在所有业务应用与外部大模型供应商之间，架设一层统一的高性能 **LLM Gateway（大模型统一网关）**——对外暴露标准的 **OpenAI 兼容协议**（`POST /v1/chat/completions`），对内统一接管**鉴权、RPM/TPM 限流、多上游路由与自动降级、SSE 流式转发、断连止损与异步计费账本**。

```mermaid
flowchart LR
    Client["业务客户端 / Agent / SDK<br/>(统一 OpenAI 兼容协议)"] --> Auth["1. API Key 鉴权<br/>识别 TenantID"]
    Auth --> RL["2. Redis Lua 双维限流<br/>RPM + TPM 原子预扣 (Reserve)"]
    RL -- "超限" --> R429["返回 HTTP 429<br/>+ Retry-After"]
    RL -- "放行" --> Router["3. 多上游权重路由器<br/>健康冷却 + 首字节前 Fallback"]

    Router -->|"主通道 (权重优先)"| Up1["上游 A: OpenAI / Mock Primary"]
    Router -. "429 / 5xx / TTFT超时<br/>首字节前无缝切换" .-> Up2["上游 B: DeepSeek / Ollama Backup"]

    Up1 --> Proxy["4. SSE 流式代理引擎<br/>Flusher 零缓冲 + TCP 背压<br/>+ r.Context() 断连止损"]
    Up2 --> Proxy
    Proxy -->|"实时 Chunk 透传"| Client

    Proxy -. "流结束 / 断连后<br/>独立短超时 Context" .-> Recon["5. 配额回补 Reconcile<br/>多退少补 Redis TPM"]
    Proxy -. "非阻塞投递有界 Channel" .-> Billing["6. 异步计费账本<br/>整数 MicroUSD + 幂等落库"]
```

---

### 3.2 拆透 SSE 协议与 Go 服务端流式背压（Backpressure）

#### 1) 先搞懂 SSE 的真实字节格式（Wire Format）

很多前端只调过封装好的 SDK，却没看过网络上真实飞过的原始字节。**SSE（Server-Sent Events，服务端推送事件）** 并不是什么神秘的新网络协议，它就是运行在普通 **HTTP/1.1 分块传输编码（Chunked Transfer Encoding）** 或 HTTP/2 流之上的**纯文本长连接响应**！

只要满足以下 **4 条硬规则**，任何标准客户端（浏览器 `fetch`、OpenAI SDK、`curl.exe -N`）都能立刻逐字渲染：

1. **必须设置 4 个关键响应头**（少任何一个都可能在生产环境翻车）：
   ```http
   HTTP/1.1 200 OK
   Content-Type: text/event-stream
   Cache-Control: no-cache
   Connection: keep-alive
   X-Accel-Buffering: no
   ```
   > **血泪经验：什么是 `X-Accel-Buffering: no`？**  
   > 本地开发时你直连 Go 服务，打字机效果丝般顺滑；一上测试/生产环境套了一层 **Nginx 反向代理**，突然变成“卡住 15 秒然后一口气全部蹦出来”！原因就是 Nginx 默认会先把后端响应攒满 4KB~8KB 缓冲区再发给浏览器。加上响应头 `X-Accel-Buffering: no` 就能命令 Nginx 立刻关闭该连接的响应缓冲，见一帧转一帧！

2. **事件分隔符铁律**：每条 SSE 事件以 `data: ` 开头，以**连续两个换行符 `\n\n`** 作为一条完整事件的结束边界：
   ```text
   data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"你好"}}]}

   data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"，架构师！"}}]}

   data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}

   data: [DONE]

   ```
3. **心跳保活注释**：以冒号开头的行（如 `: keep-alive\n\n`）会被 SSE 客户端自动忽略，但在长思考模型（如推理 30 秒才吐第一个字）场景下，每 10~15 秒发送一条注释心跳，可防止中间负载均衡器（ALB/SLB）误判空闲连接超时而掐断 TCP！
4. **强制注入 `stream_options: {"include_usage": true}`**：OpenAI 兼容流式接口**默认不在尾包返回 `usage` Token 统计**！网关转发请求给上游前，必须自动补上 `stream_options.include_usage = true`，才能在最后一个 Chunk 里拿到精确的 `prompt_tokens` 与 `completion_tokens`。

#### 2) 什么是流式背压（Backpressure），Go 服务端怎么天然处理它？

**术语通俗解释**：**背压（Backpressure）** 就是“**下游消费不过来时，通过物理管道把阻力反向传给上游，逼迫上游放慢发送速度，而不是在中间把管道撑爆**”。

想象一条水管：上游 LLM 像高压消防栓（每秒吐 200 个 Token），下游用户在地铁弱网里用旧手机（每秒只能收 5 个 Token）：
- **❌ 灾难写法（把背压搞没了）**：起一个后台 Goroutine 狂读 `upstreamResp.Body` 拼命往无界切片或超大 Channel 里塞，主协程慢慢往客户端写——上游 2 秒吐完 10MB，你的网关内存里瞬间堆满 10MB 缓冲；1000 个慢速客户端同时在线 = 10GB 内存直接 OOM！
- **✅ Go 生产级背压机制（同步串行读取-写入-Flush 闭环）**：

```mermaid
sequenceDiagram
    autonumber
    participant Up as 上游 LLM<br/>(高压吐字源)
    participant GW as Go Gateway 单协程<br/>(bufio.Reader -> w.Write -> Flush)
    participant Kernel as OS 内核 TCP 发送缓冲区<br/>(固定大小，如 64KB~256KB)
    participant SlowClient as 弱网手机客户端<br/>(消费极慢)

    Up->>GW: 发送 Chunk #1 ~ #10
    GW->>Kernel: w.Write(line) + rc.Flush()
    Kernel->>SlowClient: 按 TCP 滑动窗口慢慢发送
    Note over Kernel,SlowClient: 弱网客户端 ACK 极慢 -> 内核发送缓冲区被填满！
    GW->>Kernel: 尝试写入 Chunk #11 -> Write() 自动阻塞让出 CPU（GMP 挂起 G，不占线程！）
    Note over Up,GW: 因为 GW 暂停调用 reader.ReadBytes()，<br/>GW 与上游之间的 TCP 接收窗口也随之缩为 0 -> 上游自动减速！
    SlowClient-->>Kernel: 消化了一批字节，返回 TCP ACK
    Kernel-->>GW: 缓冲区腾出空间，Write() 恢复返回！
    GW->>Up: 继续读取 Chunk #12
```

**为什么这种“单协程读一行 → 写一行 → Flush”在 Go 里既省内存又高并发？**
1. **内存常数级 `O(1)`**：每个活跃流只占一个 16KB 的 `bufio.Reader` 缓冲区，10,000 个并发长流只占 ~160MB 内存，绝不会因为慢客户端导致内存泄漏！
2. **阻塞不浪费 OS 线程**：回顾 Stage 1 的 [GMP 调度模型](../01-go-internals/05-goroutine-and-gmp-scheduler.md)——当 `w.Write()` 因为慢客户端 TCP 缓冲区满而阻塞时，Go Runtime 网络轮询器（`netpoller` / epoll / IOCP）会立刻把当前 Goroutine 挂起，底层 CPU 线程瞬间切去服务其他 9,999 个活跃请求！
3. **Go 1.20+ 推荐用 `http.NewResponseController(w)`**：
   - 传统写法靠类型断言 `flusher, ok := w.(http.Flusher)`，但一旦你在 Gin 或自定义中间件里包了一层 `ResponseWriter` 却忘了实现 `Flush()` 或 `Unwrap()`，类型断言就会默默失败变成全量缓冲！
   - `rc := http.NewResponseController(w)` 会自动穿透规范的 `Unwrap()` 包装链调用底层 `Flush()`，并且允许你在单条流式请求上调用 **`rc.SetWriteDeadline(time.Time{})`** 清除全局 `http.Server.WriteTimeout`！

> **致命隐藏大坑：`http.Server.WriteTimeout` 与 `http.Client.Timeout`！**  
> 在 Stage 2 我们强调过普通 REST API 一定要给 `http.Server` 配 `WriteTimeout: 15 * time.Second` 防慢攻击。  
> **但到了 LLM 流式接口，这是一个 100% 必炸的雷**：如果一次长代码生成持续了 45 秒，到了第 15 秒 Go `http.Server` 会无情掐断 TCP 连接！  
> **正确姿势（三段式精细超时体系）**：
> - **服务端**：SSE 路由入口调用 `rc.SetWriteDeadline(time.Time{})` 解除总写超时（或在每帧 `Write` 前动态设置 `rc.SetWriteDeadline(time.Now().Add(15 * time.Second))` 既不断正常长流，又能踢掉彻底卡死的僵尸慢客户端！）；
> - **客户端（网关调上游）**：`http.Client.Timeout` 必须为 **`0`**，拆解为 **拨号超时（`DialContext: 5s`）+ 首字响应头超时（`TTFTTimeout: 10s`）+ 帧间静默超时（`ChunkIdleTimeout: 15s`）**——每收到上游一帧就 `idleTimer.Reset()` 重置计时器；如果上游吐完第 1 帧后彻底卡死超过 15 秒，主动 `cancelUpstream()` 并向客户端发送结构化 `event: error` 后优雅收敛，彻底杜绝僵尸流泄漏！

#### 3) 衔接项目三 `AetherGate`：在 Gin 框架里怎么写生产级 SSE 转发？

项目三 `AetherGate` 使用 **Gin** 对外暴露 `/v1/chat/completions`。很多初学者会纠结：“Gin 自带了 `c.SSEvent("message", data)`，我是不是该直接调它？”  
**答案：对于 OpenAI 透明流式代理，严禁直接用 `c.SSEvent()`！** 因为：
1. `c.SSEvent("message", rawLine)` 会自动给你套一层额外的 `event:message\n` 且把你的字符串再做一次转义，破坏原生 OpenAI SDK 的增量解析；
2. Gin 的 `c.Writer` 本身完整实现了标准 `http.ResponseWriter` 与 `http.Flusher`（同时提供 `c.Request.Context()` 传递断连信号）。因此，在 Gin Handler 中只需直接把 **`c.Writer` 和 `c.Request`** 交给与标准库完全一致的流式转发引擎即可，或写成：

```go
func (h *ChatHandler) Completions(c *gin.Context) {
	// Gin 中 c.Writer 就是标准 http.ResponseWriter（且支持 Flush），
	// c.Request.Context() 就是客户端断连取消上下文！
	// 直接复用纯 net/http 的流式核心引擎，零框架耦合！
	h.gateway.ServeHTTP(c.Writer, c.Request)
}
```

> **提示**：如果你在 Gin 里挂载了自定义的响应日志中间件，务必确保其包装后的 `gin.ResponseWriter` 保留了底层的 `Flush()` 方法（或实现 `Unwrap() http.ResponseWriter`），否则会悄悄破坏实时吐字！

---

### 3.3 客户端断连止损：为什么忘传 `r.Context()` 会让你赔掉整张信用卡？

假设用户问了一个大问题：“帮我写一份 8,000 字的完整商业计划书”。AI 刚吐出前 3 行，用户发现 prompt 写错了，立刻点击浏览器上的 **“停止生成（Stop Generating）”**（前端触发 `AbortController.abort()`，关闭 HTTP 连接）。

接下来发生的事情，决定了你是“业余脚本手”还是“资深后端架构师”：

```mermaid
sequenceDiagram
    autonumber
    participant Browser as 前端浏览器
    participant GW as Go LLM Gateway
    participant Up as 上游 LLM (按 Token 计费)
    participant Redis as Redis 配额 & 异步账本

    Browser->>GW: POST /v1/chat/completions (stream=true)
    GW->>Up: http.NewRequestWithContext(r.Context(), ...)
    Up-->>GW: Chunk #1, #2, #3
    GW-->>Browser: 实时 Flush Chunk #1, #2, #3
    Browser--xGW: 用户点“停止生成” -> 断开 TCP 连接！
    Note over GW: Go net/http 监测到连接关闭<br/>立刻触发 r.Context().Done()！
    GW--xUp: 派生 streamCtx 瞬间取消 -> 关闭上游 TCP 连接！
    Note over Up: 上游推理引擎收到断连/取消<br/>立即停止后续 18 帧推理（省下 85% Token 费！）
    GW->>Redis: ⚠️ 用独立短超时 Context（绝不能用已取消的 r.Context()！）<br/>1) 按已吐出 3 帧估算 Token 回补多余 TPM 预扣<br/>2) 异步记账（Estimated=true, ClientCanceled=true）防白嫖！
```

这里暗藏 **两个极易忽略的架构师级细节**（我们在 Mini-Lab 2 里都已经写成自动化 `-race` 单元测试验证过了！）：

1. **细节一：断连后不能“免费放走”已生成的 Token！**
   - 因为客户端在中途断开，上游没来得及发送最后那条带 `usage` 的帧。如果网关只在收到 `chunk.Usage != nil` 时才计费，羊毛党写个脚本每次在倒数第 2 个字主动断开连接，就能**永久零元白嫖**你的大模型额度！
   - **解法**：在转发 SSE 每一帧的旁路中，用一个轻量 `strings.Builder` 顺手累积已成功发出的 `delta.Content` 文本。正常结束时用上游精确 `usage`；中途断连时用 `EstimateTokens(streamedText.String())` 对已吐出部分兜底估算入账，并标记 `Estimated = true, ClientCanceled = true` 供财务审计！
2. **细节二：流后收尾（回补 Redis 配额 / 写账单）严禁复用 `r.Context()`！**
   - 当客户端断连触发退出循环时，`r.Context()` 已经处于 **`context.Canceled`** 状态！如果你顺手把 `r.Context()` 传给 `limiter.Reconcile(r.Context(), ...)`，Redis 客户端会**连发包都不发直接报 `context canceled` 失败**——结果租户预扣的 4,000 TPM 额度被白白锁死整整一分钟！
   - **解法**：收尾回补必须使用独立短超时上下文 `context.WithTimeout(context.Background(), 2*time.Second)`（或 Go 1.21+ 的 `context.WithoutCancel(r.Context())` 保留 TraceID 同时剥离取消信号）！

---

### 3.4 多上游权重路由、故障冷却与“首字节前 Fallback 红线”

生产级 AI 网关通常给同一个逻辑模型（例如 `gpt-4o-mini` 或业务别名 `smart-fast`）绑定多个上游通道：
- **Priority 1（主层）**：OpenAI 官方通道（权重 70）+ Azure OpenAI 通道（权重 30）
- **Priority 2（降级备胎层）**：DeepSeek / 本地 Ollama（仅当 Priority 1 全部故障时启用）

#### 关键状态转移与 Fallback 边界铁律

请死死记住下面这张**“能否触发 Fallback”红黑边界表**——这是区分玩具代理和生产网关的分水岭：

| 故障发生阶段 / 错误类型 | 能否透明 Fallback 到备用上游？ | 底层原因与正确动作 |
| :--- | :--- | :--- |
| **拨号前 / 首字节前**：上游返回 `429`、`500`、`502`、`503`、`504` | **✅ 必须 Fallback！** | 客户端尚未收到任何 HTTP 响应头；立刻标记该上游进入 **Cooldown 冷却期**（如 15 秒，避免后续并发继续撞墙），无缝切换到下一个候选上游 |
| **拨号前 / 首字节前**：TCP 建连失败、TLS 失败、**TTFT 首字响应头超时** | **✅ 必须 Fallback！** | 上游假死卡住，立刻取消本次上游请求并切换备通道 |
| **首字节前**：上游返回 `400 Bad Request`、`401/403`、`404` | **❌ 严禁 Fallback！** | 这是请求参数错误或权限问题，换 10 个备通道照样报错且白白放大延迟；直接透传错误给客户端，**不标记上游不健康** |
| **首字节前**：客户端自己断开（`r.Context().Err() == context.Canceled`） | **❌ 严禁 Fallback！** | 用户自己不要结果了，立刻退还预扣配额并结束，千万别误伤上游健康状态 |
| **首字节已发出后（HTTP `200 OK` 和第 1 个 Chunk 已经 Flush 给客户端）** | **❌ 绝对不能透明重启 Fallback！** | HTTP 响应头已提交，且半截话已经展示在用户屏幕上，强行拼另一个模型的全新回答会产生精神分裂式乱码！此时只能发送规范的 SSE 错误事件帧（如 `data: {"error":...}\n\n`）并优雅结束流，由前端提示“连接中断，点击重试” |

---

### 3.5 RPM + TPM 两阶段分布式限流（Redis Lua）与异步计费账本

#### 1) 为什么 LLM 限流比普通后端多一个“鸡生蛋”难题？

传统后端做限流（参考 Stage 3 [04a 高可用稳定性工程](../03-distributed-arch/04a-resilience-patterns.md)），每个请求一律扣 `1` 个令牌。但在 LLM 网关里：
- 请求 A：`"你好"` → 消耗 15 个 Token（\$0.0001）
- 请求 B：附带一份 60 页财报要求总结 → 消耗 80,000 个 Token（\$0.40）

两者的算力与资金消耗相差 **4,000 倍**！因此必须同时限制：
- **RPM（Requests Per Minute）**：防高频连接打爆网关与上游连接数；
- **TPM（Tokens Per Minute）**：防大文本请求刷爆上游 Token 配额与租户账单。

**“鸡生蛋”难题**：请求刚到达网关、还没发给上游 LLM 之前，我们只知道输入的 `prompt_tokens`（可本地估算），**根本不知道模型待会儿会生成 20 个 Token 还是 4,000 个 Token**！如果等流结束了再扣 TPM，100 个并发大请求会瞬间同时冲过闸门把上游打崩！

#### 2) 工业界标准解：两阶段“预估预扣（Reserve）+ 流后回补（Reconcile）”

1. **阶段一（请求放行前 — `Reserve`）**：
   - 计算保守预扣量：`estimated_total = EstimateTokens(prompt) + min(req.MaxTokens, DefaultMaxTokens)`；
   - 在 **单个 Redis Lua 脚本** 内**原子执行**：同时校验 `cur_rpm + 1 <= RPM` **且** `cur_tpm + estimated_total <= TPM`；两者都通过才一起 `INCR` / `INCRBY`，任意一个超限直接返回 `429` 且**绝不污染另一个计数器**！
   - 记录本次命中的 `WindowBucket`（分钟槽号）与 `ReservedTokens` 组成一张 `QuotaReservation` 凭证。
2. **阶段二（流式结束或断连后 — `Reconcile`）**：
   - 拿到真实消耗 `actual_tokens = prompt_tokens + completion_tokens`；
   - 计算差额 `diff = actual_tokens - reserved_tokens`（通常为负数，因为模型没吐满 `max_tokens`）；
   - 调用第二个 Redis Lua 脚本，按原 `WindowBucket` 键执行多退少补（使用 `SET key next_val KEEPTTL` 保持原窗口过期时间不变，且归零兜底不变成负数）！

#### 3) 异步计费账本的 3 条生产红线

1. **绝不在 SSE 主协程同步 `INSERT` 数据库**：PostgreSQL 一次抖动或锁等待就会拖住流收尾并耗尽连接池。必须通过**非阻塞有界缓冲 Channel**（单机聚合批量写）或 **Redis 作业队列（`asynq`）** 解耦落账。
2. **金钱严禁用 `float64` 累加**：在 IEEE-754 浮点数里，`0.1 + 0.2 = 0.30000000000000004`，累加百万条账单会出现对不上账的财务灾难！生产统一使用整数 **`int64` `MicroUSD`**（`1 USD = 1,000,000 MicroUSD`，百万分之一美元）做纯整数运算并向上取整。
3. **优雅停机顺序铁律**：收到 `SIGTERM` 后，必须 **先 `httpServer.Shutdown()` 等待所有进行中的 SSE 流结束并完成最后一笔 `Enqueue()` → 再 `ledger.Close()` 关闭 Channel 并排空内存里剩余的账单落库**，同时 `Enqueue`/`Close` 需加 `sync.RWMutex` 防并发 `send on closed channel` panic！

---

### 3.6 完整可运行代码剖析（来自 Mini-Lab 2）

下面摘录 Mini-Lab 2 核心引擎中经过 `go test -race` 实战验证的关键代码片段（完整可运行工程位于 [`labs/lab02-llm-gateway-and-rag/internal/gateway/`](./labs/lab02-llm-gateway-and-rag/internal/gateway/)）：

#### 片段 A：TTFT 独立超时控制 + `r.Context()` 级联止损（`proxy.go`）
```go
func (g *Gateway) dialUpstream(parentCtx context.Context, u Upstream, payload []byte) (*http.Response, context.CancelFunc, error) {
	// 1. 从客户端的 r.Context() 派生子 Context：只要浏览器断开，上游推理连接立刻被取消！
	streamCtx, streamCancel := context.WithCancel(parentCtx)

	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, u.BaseURL+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		streamCancel()
		return nil, nil, &UpstreamError{Provider: u.Name, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")

	// 2. 只给“等待上游响应头（TTFT）”设定时器，而不是给整条流设死 30s 总超时！
	ttft := u.TTFTTimeout
	if ttft <= 0 {
		ttft = 10 * time.Second
	}
	ttftTimer := time.AfterFunc(ttft, streamCancel)

	resp, err := g.client.Do(req)
	ttftTimer.Stop() // 响应头到达即停止 TTFT 倒计时，后续长流传输不受限制！
	if err != nil {
		streamCancel()
		return nil, nil, &UpstreamError{Provider: u.Name, Err: err}
	}
	// 非 2xx 状态码必须读完短错误体并 Close() 释放连接，交给外层决定是否 Fallback！
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		streamCancel()
		return nil, nil, &UpstreamError{Provider: u.Name, StatusCode: resp.StatusCode, Body: string(errBody)}
	}
	return resp, streamCancel, nil
}
```

#### 片段 B：零缓冲 SSE 透传、无 64KB 截断隐患与断连兜底计费（`proxy.go`）
```go
	// 禁用各级代理缓冲，确保实时打字机效果
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	// 解除可能从 http.Server 继承的写超时，防止长流在中途被硬掐断
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.Flush()

	// 防僵尸流：若上游吐完首帧后静默卡死超过 ChunkIdleTimeout，主动取消上游释放协程！
	var idleTimedOut atomic.Bool
	idleTimer := time.AfterFunc(g.cfg.ChunkIdleTimeout, func() {
		idleTimedOut.Store(true)
		cancelUpstream()
	})
	defer idleTimer.Stop()

	// 使用 bufio.Reader 而非 bufio.Scanner：彻底规避默认 64KB 单行超限炸裂！
	reader := bufio.NewReaderSize(resp.Body, 16*1024)
	for {
		if r.Context().Err() != nil {
			clientCanceled = true
			break
		}
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			idleTimer.Reset(g.cfg.ChunkIdleTimeout) // 收到新字节即续命，长流永不被误杀
			// ...（旁路解析 delta.Content 与尾包 usage）...

			// 原样写出并 Flush：慢客户端 TCP 窗口满时 Write 自然阻塞，反向对上游施加背压！
			if _, writeErr := w.Write(line); writeErr != nil {
				clientCanceled = true
				break
			}
			if trimmed == "" || strings.HasPrefix(trimmed, "data:") {
				if flushErr := rc.Flush(); flushErr != nil {
					clientCanceled = true
					break
				}
			}
		}
		if readErr != nil {
			break
		}
	}

	// 流后回补必须用独立短超时 Context，绝不能复用已取消的 r.Context()！
	g.reconcileBestEffort(reservation, promptTokens+compTokens)
```

#### 片段 C：Redis Lua 原子双维限流预扣脚本（`ratelimit.go`）
```lua
local rpm_key = KEYS[1]
local tpm_key = KEYS[2]
local rpm_limit = tonumber(ARGV[1])
local tpm_limit = tonumber(ARGV[2])
local est_tokens = tonumber(ARGV[3])
local ttl_sec = tonumber(ARGV[4])

local cur_rpm = tonumber(redis.call("GET", rpm_key) or "0")
local cur_tpm = tonumber(redis.call("GET", tpm_key) or "0")

-- 必须两个维度都先检查通过，再一起扣减，避免“RPM 扣了但 TPM 失败”导致配额泄漏！
if rpm_limit > 0 and (cur_rpm + 1) > rpm_limit then
    return {0, "rpm_exceeded", math.max(0, rpm_limit - cur_rpm), math.max(0, tpm_limit - cur_tpm)}
end
if tpm_limit > 0 and (cur_tpm + est_tokens) > tpm_limit then
    return {0, "tpm_exceeded", math.max(0, rpm_limit - cur_rpm), math.max(0, tpm_limit - cur_tpm)}
end

local new_rpm = redis.call("INCR", rpm_key)
if new_rpm == 1 then redis.call("EXPIRE", rpm_key, ttl_sec) end
local new_tpm = redis.call("INCRBY", tpm_key, est_tokens)
if cur_tpm == 0 then redis.call("EXPIRE", tpm_key, ttl_sec) end

return {1, "", math.max(0, rpm_limit - new_rpm), math.max(0, tpm_limit - new_tpm)}
```

**本机运行验证命令（Windows PowerShell，零 API Key 直接跑通）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag
go test -v -race -run TestUnit ./internal/gateway
go run ./cmd/gateway-demo
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：给上游 `http.Client` 设置了全局 `Timeout: 30 * time.Second`
- **❌ 错误写法**：
  ```go
  // 灾难！http.Client.Timeout 是“建连 + 等首字 + 读完整个 Body”的总时长！
  // 推理模型思考 10 秒 + 吐字 25 秒 = 35 秒，第 30 秒时所有长回答全部神秘截断报错！
  client := &http.Client{Timeout: 30 * time.Second}
  ```
- **✅ 正确写法**：
  ```go
  // Client.Timeout 设为 0，由 DialContext 控制建连超时 + time.AfterFunc 控制 TTFT 首字超时！
  client := &http.Client{
      Transport: &http.Transport{
          DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
          MaxIdleConnsPerHost: 50,
      },
      Timeout: 0,
  }
  ```

### 坑 2：用默认 `bufio.NewScanner(resp.Body)` 逐行读 SSE
- **❌ 错误写法**：
  ```go
  // 灾难！bufio.Scanner 默认单行最大缓冲仅 64KB（bufio.MaxScanTokenSize）！
  // 当大模型返回超大 Function Call JSON 参数、Base64 图片或超长单行代码块时，
  // scanner.Scan() 直接返回 false 且 scanner.Err() == bufio.ErrTooLong，流式回答拦腰截断！
  scanner := bufio.NewScanner(resp.Body)
  for scanner.Scan() { ... }
  ```
- **✅ 正确写法**：
  ```go
  // 使用 bufio.NewReaderSize + ReadBytes('\n')，天然支持任意长度单行且无 64KB 崩溃雷！
  reader := bufio.NewReaderSize(resp.Body, 16*1024)
  for {
      line, err := reader.ReadBytes('\n')
      // 处理 line ...
      if errors.Is(err, io.EOF) { break }
  }
  ```

### 坑 3：拿 `context.Background()` 调上游，或者流后拿 `r.Context()` 回补 Redis
- **❌ 错误写法**：
  ```go
  // 双重血坑：
  // 坑 A：上游请求用 context.Background() -> 前端关网页后上游继续吐完 4000 Token 白烧钱！
  upReq, _ := http.NewRequestWithContext(context.Background(), "POST", url, body)
  // 坑 B：流断连后拿 r.Context() 去退还 Redis 预扣额度 -> 直接报错 context canceled！
  _ = limiter.Reconcile(r.Context(), reservation, actualTokens)
  ```
- **✅ 正确写法**：
  ```go
  // 调上游必须派生自 r.Context()（断连即止损）；
  upReq, _ := http.NewRequestWithContext(r.Context(), "POST", url, body)
  // 流后回补与记账必须使用独立短超时 Context（或 context.WithoutCancel）！
  reconcileCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
  defer cancel()
  _ = limiter.Reconcile(reconcileCtx, reservation, actualTokens)
  ```

### 坑 4：忘了 `X-Accel-Buffering: no` 或忘了在每帧后调用 `Flush()`
- **❌ 错误写法**：只写 `w.Write(line)` 不调 `Flush()`，或者漏设 `X-Accel-Buffering: no`——结果 `net/http` 默认 4KB 缓冲或生产 Nginx 代理缓冲把流式接口退化成“白屏 15 秒后瞬间吐完”的伪流式！
- **✅ 正确写法**：强制写入 `Content-Type: text/event-stream`、`Cache-Control: no-cache`、`X-Accel-Buffering: no`，并通过 `http.NewResponseController(w).Flush()` 在每个 SSE 事件边界立即刷出内核缓冲。

### 坑 5：在异步计费 Channel 上并发 `Enqueue()` 与 `Close()` 引发 `send on closed channel` Panic
- **❌ 错误写法**：停机时直接 `close(ch)` 而未加读写锁保护且未先等 HTTP Server 排空——正在收尾的 SSE 协程往已关闭的 Channel 塞账单，进程优雅停机变成 **Panic 崩溃丢账单**！（这也是我们在写 Mini-Lab 2 时被 `go test -race` 现场抓出来的真实隐患！）
- **✅ 正确写法**：停机时先调用 `httpServer.Shutdown(ctx)` 等待在途 SSE 请求全部退出，再调用 `ledger.Close(ctx)`；同时在 `AsyncBillingLedger` 内部用 `sync.RWMutex` + `closed` 标志保护 `Enqueue` 与 `Close`，确保 100% 无 Panic、无 Data Race。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：什么时候该自建 Go LLM Gateway，什么时候用现成网关？

| 方案 | 适用场景 | 优势 | 代价与风险 |
| :--- | :--- | :--- | :--- |
| **直接用开源网关（LiteLLM / One-API / Higress）** | 10 人以下初创团队、快速跑通多模型代理与基础额度控制 | 零开发成本，自带上百种 Provider 协议适配与管理后台 | 深度定制复杂（如对接自有租户计费体系、RAG/Agent 深度联动、高并发 Python LiteLLM 内存与 GIL 瓶颈） |
| **Go 自建轻量 LLM Gateway（如项目三 `AetherGate`）** | 中大型 AI 产品底座、高并发 SSE 长连接（数千~数万并发）、强自定义路由/成本控制/合规审计 | 单二进制低内存、天然高并发 TCP 背压、与业务数据库/鉴权/RAG/Agent 共享领域契约 | 需自行维护各家 Provider 的协议适配器与流式解析边界测试 |
| **在 Gin/标准库内直接集成代理模块** | 单体起步阶段（日活 < 1万，暂不需要独立部署网关集群） | 架构最简单，减少一次内网网络跳转 | 与业务服务共享进程资源，大流量流式连接可能挤占普通 CRUD 接口文件描述符（FD） |

### 5.2 AI 生成代码审查哨兵

> 如果你让 AI（ChatGPT / Claude / Cursor）帮你写一段“Go SSE 大模型流式代理 + 限流计费”，**AI 生成的代码表面看起来非常优雅，但 90% 的概率会藏着下面 5 颗线上定时炸弹，审代码时必须逐行盯紧**：
> 1. **搜 `http.Client{Timeout:` 与 `http.Server{WriteTimeout:`**：AI 极爱习惯性给两者都填上 `30 * time.Second`，直接把所有超过 30 秒的长流式对话一刀砍断！
> 2. **搜 `bufio.NewScanner`**：AI 写逐行读 SSE 几乎清一色用 `bufio.NewScanner`，一遇超长 JSON/Tool Call 立刻触发 `ErrTooLong` 截断！
> 3. **搜 `r.Context()` 传给了谁**：确认上游 `NewRequestWithContext` **用了** `r.Context()`（断连止损），而流结束后的 `Reconcile` / 写账单 **绝不能直接用** `r.Context()`！
> 4. **搜 `INCR` 是否独立于检查**：AI 常把限流写成先 `GET` 判额度、再 `INCR`——高并发下直接竞态穿透；必须审查是否用 **Redis Lua 原子脚本** 把 RPM 和 TPM 的检查与扣减合二为一！
> 5. **搜 `float64` 与 `go func()` 落账**：AI 爱在流结束时用 `float64` 算钱，并随手写个裸 `go db.Create(&bill)`——进程发版重启瞬间丢账单且高并发下打爆数据库连接池；必须改为整数 `MicroUSD` + 有界异步队列 + 优雅停机排空！

---

## 6. 动手实验（Hands-on）

- **实验目录**：[`docs/04-ai-era-architecture/labs/lab02-llm-gateway-and-rag`](./labs/lab02-llm-gateway-and-rag/README.md)
- **实验目标**：零 API Key 成本，在本机亲眼验证 **SSE 零缓冲转发、客户端断连上游秒停、主通道 429 自动切换备通道、RPM/TPM 两阶段预扣回补** 以及 **Redis 7 Lua 分布式限流**！
- **操作步骤（Windows PowerShell）**：
  1. 运行单元测试与 `-race` 数据竞态检查（无需 Docker）：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag
     go vet ./...
     go test -v -race -run TestUnit ./internal/gateway
     ```
  2. 运行全链路流式演示 Demo：
     ```powershell
     go run ./cmd/gateway-demo
     ```
  3. （进阶）启动本机 `infra/` Redis 7（`docker compose --profile core up -d`），验证真实 Redis Lua 原子限流脚本：
     ```powershell
     $env:REQUIRE_DOCKER="1"
     go test -v -race -run TestIntegration_RedisLua ./internal/gateway
     Remove-Item Env:REQUIRE_DOCKER
     ```
- **预期输出 / 验收标准**：
  - `go test -v -race` 全部 `PASS`，零 `DATA RACE`；
  - `gateway-demo` 输出中清晰看到：
    - `[场景 2]` 中上游全量本应吐 21 帧，客户端读完 3 帧取消后上游仅吐 **3 帧**即立刻停止（`Upstream CanceledStreams=1`），且异步账本中 `req-002` 依然记录了 `Estimated=true | Canceled=true | Cost=103 MicroUSD`；
    - `[场景 3]` 注入主通道 429 后自动降级为 `Provider=deepseek-backup` 且返回 `HTTP 200`；
    - `[场景 4]` 命中 `RPM=3` 后直接拦截返回 `HTTP 429`，且注意到 `RemTPM` 因前面请求执行了 `Reconcile` 回补而从 `54` 恢复到了 `89`！

---

## 7. 思考题与自测（Check Your Understanding）

1. **故障分析题**：你的 Go LLM Gateway 在本机用 `curl.exe -N` 测试打字机流式吐字一切正常，但部署到线上（架构为 `浏览器 → Nginx → Go LLM Gateway → OpenAI`）后，用户反馈页面总是转圈 12 秒，然后整段回答瞬间全部刷出来。请按从外到内的顺序列出至少 **3 个最可能的根因** 及对应的排查/修复办法。
2. **协议与架构边界题**：假设某次流式对话中，上游主模型 `openai-primary` 已经吐出了 30% 的回答（HTTP `200 OK` 已返回，前 15 个 SSE 帧已渲染到用户屏幕上），突然上游服务器网络闪断报错 `EOF`。此时你的网关**应不应该**在后台默默发起一次对 `deepseek-backup` 的 Fallback 请求并把新结果继续拼到同一个 SSE 流里？为什么？正确做法是什么？
3. **分布式限流权衡题**：在“预估预扣（Reserve）+ 流后回补（Reconcile）”两阶段 TPM 限流中，如果某租户的 TPM 上限是 `10,000`，而你默认把每个没传 `max_tokens` 的请求都按 `4,096` 预扣，当该租户同时并发发起 4 个简短问答（实际每个只消耗 100 Token）时，会发生什么现象？你会如何优化预扣策略？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（线上伪流式排查 3 大根因）**：
   - **根因 A（最常见，占 80%）**：Nginx 反向代理默认开启 `proxy_buffering on`，会把后端响应攒满 4KB~8KB 再发给浏览器。修复：Go 网关响应头强制加 `X-Accel-Buffering: no`，并在 Nginx location 中配置 `proxy_buffering off; proxy_http_version 1.1; proxy_set_header Connection '';`。
   - **根因 B**：Nginx 或 Go 中间件开启了 **Gzip 压缩**！Gzip 算法为了高压缩率必须攒够一大块数据才能压缩刷出，会彻底破坏 SSE 逐帧实时性。修复：对 `text/event-stream` 禁用 Gzip 压缩。
   - **根因 C**：Go 服务端中间件包装了 `http.ResponseWriter`（如日志/响应录制中间件）但未实现 `Unwrap() http.ResponseWriter`，导致 `http.Flusher` / `ResponseController.Flush()` 失效，或者业务代码漏调用 `Flush()`。

2. **参考思路 2（首字节后严禁透明 Fallback）**：
   - **绝对不能默默把备用模型的回答继续拼在同一个 SSE 流里！**
   - **原因**：① 协议层面，HTTP 200 和前 15 帧已经发给客户端，你无法“撤回”屏幕上的文字；② 语义层面，备用模型从头重新回答，拼接在主模型说了一半的句子后面，会变成毫无逻辑的“拼接怪物”；③ 如果把已生成的 30% 文本当做 assistant prefix 让备模型续写，不仅延迟暴增、逻辑风格割裂，还涉及二次计费纠纷。
   - **正确做法**：严格遵守 **“首字节前可无感 Fallback，首字节后只做优雅报错收敛”**——向当前流写入一条结构化 error event（如 `event: error\ndata: {"code":"upstream_interrupted","partial":true}\n\n`），关闭流，按已发送的 30% Token 做估算结算并回补剩余配额，由前端优雅提示“生成中断”并提供一键重试按钮。

3. **参考思路 3（过度预扣导致的并发“假限流”优化）**：
   - **现象**：4 个并发请求各自预扣 `4,096` Token，前 2 个请求就瞬间占走 `8,192` 额度，第 3、4 个请求明明只需要 100 Token 却会被错误触发 `429 tpm_exceeded`（虽然 2 秒后前两个流结束会回补，但瞬时并发已经失败了）！
   - **架构师优化方案**：
     1. **动态历史分位估算**：按模型或业务场景设置合理的默认预估输出上限（如普通聊天默认预扣 `512` 而非 `4096`，仅当调用方显式传 `max_tokens` 时按其值并设封顶上限）；
     2. **滑动窗口 + 短突发透支容忍（Soft Burst）**：允许预扣阶段按 `prompt_tokens + min(max_tokens, 512)` 轻量预扣，流结束后若真实消耗超额（`diff > 0`），把超额部分记入当前窗口甚至透支扣减下一分钟额度（Debt Carry-over），兼顾并发体验与长期成本刚性约束！

</details>
