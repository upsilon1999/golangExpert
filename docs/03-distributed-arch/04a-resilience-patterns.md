# 04a — 高可用稳定性工程：限流、熔断、`singleflight`、退避重试与并发扇出

> **所属阶段**：Stage 3B — 高可用容错治理与稳定性工程  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [03 — 微服务拆分边界、Protobuf 演化规范与 gRPC 生产实战](./03-grpc-and-service-boundaries.md)
> - [02 — 分布式一致性、Redis + Lua 原子预扣、分布式锁与 Transactional Outbox](./02-distributed-consistency-and-locks.md)
> - [04a — Redis 核心原理与高并发缓存架构模式](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md)
> - [08 — `context.Context` 树形取消与防泄漏](../01-go-internals/08-context-propagation-and-lifecycle.md)  
> **下一篇**：[04b — 可观测性三位一体（OTel / Prometheus / Grafana / Jaeger）与接口变慢 10 分钟排障 SOP](./04b-observability-and-troubleshooting-sop.md)  
> **配套实验**：[Mini-Lab 3 — 高可用稳定性工程与 OpenTelemetry 可观测性实战](./labs/lab03-resilience-and-observability/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够讲清分布式系统中**“下游变慢如何演化为全站级联雪崩（Cascading Failure）”**的物理链路，并正确排布五大稳定性防线的执行顺序。
- [ ] 能够对比**固定窗口、滑动窗口、漏桶、令牌桶**四种限流算法的本质差异，独立实现单机令牌桶（`golang.org/x/time/rate`）与 **Redis + Lua 集群级分布式令牌桶**。
- [ ] 能够画出并独立实现线程安全的**三态熔断器（`CLOSED` → `OPEN` → `HALF-OPEN`）**，讲清为何“主动快速失败（Fail-Fast）”反而能拯救高负载系统。
- [ ] 能够用 `SafeSingleflight` 彻底解决并发缓存击穿中的三大生产暗坑（**首请求取消连坐、共享指针 Data Race、失败结果污染**）。
- [ ] 能够实现带 **Full Jitter（全随机抖动）的指数退避重试** 与 **`errgroup` 强弱依赖分离并发扇出**，并能 5 分钟审出 AI 生成容错代码中的重试风暴与锁死隐患。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：做前端开发时，你用 **Debounce（防抖）** 防止用户手抖连点按钮，用 **`Promise.all`** 并行发 3 个请求加速页面首屏，用 **Axios 拦截器** 在断网时弹窗提示重试。  
> 进入后端分布式系统后，面对的不再是“1 个用户的 1 次手抖”，而是 **“每秒 10,000 个用户同时涌入，且任意下游（数据库 / Redis / 库存 gRPC）随时可能变慢 10 倍或宕机”**。高可用稳定性工程的核心目标只有一句话：**“当局部故障不可避免地发生时，把爆炸半径死死锁在最小范围，绝不让 1 个慢依赖拖垮整个系统！”**

| 工程问题 | 前端 / TypeScript 常见做法 | Python / 单体后端直觉 | Go 分布式高可用生产心智 |
| :--- | :--- | :--- | :--- |
| **防突发流量打爆** | 按钮 `throttle` 节流、前端防连点 | Nginx 简单配个限速或直接硬扛 | **分层限流（Rate Limiting）**：单机 `x/time/rate` 兜底 + **Redis + Lua 分布式令牌桶**控全局配额，超限立刻 `429 Too Many Requests` 快速失败 |
| **下游挂了/极慢** | `fetch` 傻等到浏览器 30s 超时弹窗报错 | `requests.get(timeout=5)` 每次都去撞墙等 5 秒 | **熔断器（Circuit Breaker）**：探测到下游错误率飙升后主动跳闸（`OPEN`），后续请求微秒级直接降级拒绝，给下游喘息恢复窗口 |
| **热点数据同时失效** | 很少遇到多用户并发击穿同一缓存 | 偶尔靠加锁或直接放任打穿数据库 | **`singleflight` 单飞合并**：同一毫秒 1000 个请求查同一个热点 SKU，只放行 1 个回源，且用 `WithoutCancel` 防止首请求取消连坐全员 |
| **偶发网络抖动重试** | Axios `axios-retry` 固定等 1 秒重试 3 次 | `tenacity` 装饰器无脑重试 | **指数退避 + Full Jitter**：随机打散重试时间消灭**重试风暴**；严格限定仅幂等操作可重试，且绝不对 `4xx` 重试 |
| **多下游数据聚合** | `Promise.all([a(), b(), c()])`（一个挂全报错） | 串行 `a(); b(); c()` 延迟叠加 | **`errgroup` 并发扇出 + 优雅降级**：强依赖任一失败立刻 `gctx` 级联取消，弱依赖（如推荐栏）内部兜底返回空切片，绝不误杀主链路 |

---

## 3. 核心原理深度剖析

### 3.1 为什么“一个接口变慢”会拖死整座大厦？（级联雪崩原理）

零后端基础的工程师经常觉得：“不就是推荐服务慢了 3 秒嘛，大不了用户多等 3 秒，怎么连登录、下单整个网站全挂了？”

看看在没有保护机制时，真实的**级联雪崩（Cascading Failure）**是如何 30 秒内发生的：

```mermaid
flowchart TD
    A["1. 下游推荐服务响应从 20ms 恶化到 3000ms"] --> B["2. 上游网关每秒涌入 500 QPS，全部阻塞等待下游"]
    B --> C["3. 并发在途请求暴涨至 500 × 3 = 1500<br/>Goroutine / TCP 连接 / DB 连接池瞬间打满！"]
    C --> D["4. 用户等不及狂点刷新 + 上游无脑重试<br/>流量瞬间放大 3~5 倍（重试风暴）！"]
    D --> E["5. 上游服务内存耗尽 OOM / CPU 100% 彻底失去响应<br/>正常接口（登录/下单）也被连接耗尽一同陪葬！"]

    style A fill:#fef7e0,stroke:#f9ab00
    style C fill:#fce8e6,stroke:#d93025
    style E fill:#d93025,color:#ffffff,stroke:#a50e0e
```

**架构师的觉悟**：在分布式系统里，**“慢”往往比“直接报错崩溃”可怕十倍！** 因为直接报错只需 1ms 就释放了连接和内存；而一个拖延 3 秒才超时的慢依赖，会像黑洞一样把上游所有宝贵的连接、协程与内存全部吸干！

因此，我们在服务链路的不同位置布置了 **5 道专业防线**：
1. **入口挡洪**：限流（Rate Limiting）——超过系统承压上限的流量直接拒之门外；
2. **热点合并**：`singleflight`——把 1000 个相同热点请求折叠成 1 次回源；
3. **快速提速**：`errgroup` 并发扇出 + 弱依赖降级——把串行耗时压缩到并行最大值；
4. **抖动自愈**：带 Full Jitter 的指数退避重试——抚平 0.1% 级别的偶发网络瞬断；
5. **故障隔离**：熔断器（Circuit Breaker）——下游真病危时果断拉闸，保护自身与下游。

---

### 3.2 限流（Rate Limiting）：四大算法图解与单机/分布式实战

**限流（Rate Limiting）** 就像游乐园热门项目的**检票闸机**：场内最多能安全容纳每秒 100 名游客，超出的人要么排队、要么直接拿到一张“请稍后再试（HTTP `429 Too Many Requests`）”的提示，绝不允许 10,000 人一拥而上把设施踩塌。

#### 3.2.1 零基础吃透四大经典限流算法

```text
1) 固定窗口（Fixed Window，例如限速 100 req/min）— ❌ 致命“临界突刺”缺陷：
   [ 00:00 ──────── 00:59 | 01:00 ──────── 01:59 ]
                   100 req | 100 req
                   ▲▲▲▲▲▲▲▲▲▲▲▲▲▲▲▲▲▲
                   短短 2 秒内涌入 200 req（瞬间击穿 2 倍限额！）

2) 滑动窗口（Sliding Window）— ✅ 消除临界突刺，精度高（常用于 Redis ZSET / 分桶计数）：
   窗口随当前时刻 t 持续向右滑动，统计 [t - 60s, t] 内的真实请求数

3) 漏桶（Leaky Bucket）— ✅ 绝对平滑恒速输出，但无法容忍合理突发：
   任意突发流量进桶 ──> [ 桶容量 C ] ──> 底部固定滴水速率（绝对匀速，突发会直接溢出丢弃）

4) 令牌桶（Token Bucket，工业界 Web API 最主流！）— ✅ 兼顾稳态限速 + 允许短时合理突发：
   恒定速率 r 往桶放令牌 ──> [ 桶上限 Burst ] ──> 请求到达取走 1 个令牌即放行（桶空则拒/等）
```

| 算法 | 核心直觉 | 允许合理瞬时突发？ | 典型适用场景 |
| :--- | :--- | :--- | :--- |
| **固定窗口** | 每分钟/每秒清零计数器 | 存在边界 2 倍突刺缺陷 | 仅适合极粗粒度的业务配额（如每日发短信上限 5 条） |
| **滑动窗口** | 统计过去连续 `W` 秒内的精确请求数 | 受限于窗口上限 | 防刷风控、精准 API 频次限制（如“任意 60 秒内最多 30 次”） |
| **漏桶** | 底部固定速率匀速流出 | **否**（强制削平所有毛刺） | 保护极脆弱的第三方支付/短信网关（对方要求绝对匀速，一点突发都不行） |
| **令牌桶** | 按 `rate` 放令牌，桶最多攒 `burst` 个 | **是**（最多允许 `burst` 瞬时突发） | **90% 的 Go API 网关与微服务入口限流首选**（应对正常用户点击小波峰极其丝滑） |

#### 深入一步：滑动窗口在 Redis 里怎么实现？为什么高并发网关常选令牌桶？
初学者常问：“既然滑动窗口这么精准，为什么不处处都用滑动窗口？”看两种滑动窗口的实现代价就秒懂了：
1. **滑动日志（Redis `ZSET` 精确记录每次请求时间戳）**：
   - 每次请求把 `score = now_ms`、`member = request_uuid` 写入 `ZSET`，用 `ZREMRANGEBYSCORE` 删掉 `now_ms - 60000` 之前的旧记录，再用 `ZCARD` 看当前窗口还剩几条。
   - **致命代价**：如果某热点接口允许每分钟 100,000 次请求，单个限流 Key 的 `ZSET` 就要在 Redis 内存里塞进 **10 万条记录**（内存暴涨成 BigKey，每次清理还消耗 $O(\log N)$ CPU）！因此仅适合**低频精细风控**（如“每分钟最多发 5 条短信”）。
2. **滑动窗口计数器（Sliding Window Counter，Nginx / Cloudflare 常用近似法）**：
   - 把当前 1 分钟和上一分钟的 2 个固定计数器按时间重叠比例加权估算：
     $$\text{当前窗口估算量} = \text{上一分钟计数} \times \left(1 - \frac{\text{当前分钟已过秒数}}{60}\right) + \text{当前分钟计数}$$
   - 只占 2 个整数字节（$O(1)$ 内存），几乎消灭边界 2 倍突刺，误差极小！
3. **对比 Redis Hash 令牌桶**：同样只占 **$O(1)$ 恒定内存（1 个 Hash 仅存 `tokens` 和 `last_ms` 2 个字段）**，既能精准控制稳态速率 `rate` 和突发上限 `burst`，又能通过调整每次消耗令牌数 `requested` 无缝支持加权接口与 AI **TPM（Token 级）限流**——这就是工业界 Go 网关首选令牌桶的根本原因！

#### 3.2.2 单机限流实战：`golang.org/x/time/rate`（惰性计算，零后台协程！）

初学者常以为“令牌桶是不是要起一个后台 `time.Ticker` 协程每秒往 Channel 里塞令牌？”  
**千万别那样写！** Go 官方扩展库 `golang.org/x/time/rate` 采用极其巧妙的**惰性计算（Lazy Refill）**：只在每次请求到达调用 `Allow()` 或 `Wait(ctx)` 时，根据 `now - lastTime` 现场用数学公式算出“这段时间应该补了多少个令牌”，**零额外 Goroutine、纯纳秒级内存运算！**

核心用法区分（摘自 [lab03/internal/resilience/ratelimit.go](./labs/lab03-resilience-and-observability/internal/resilience/ratelimit.go)）：
- **`Allow()`（非阻塞快速失败）**：**在线 HTTP / gRPC API 强烈推荐！** 桶里没令牌立刻返回 `false` → 服务端直接回 `429 Too Many Requests` + `Retry-After` 响应头，立刻释放连接和协程；
- **`Wait(ctx)`（阻塞匀速等待）**：适合**后台批处理、定时同步任务或爬虫**，需要平滑地以恒定速率请求外部 API 且能被 `ctx` 随时取消。

> **生产必踩内存泄漏坑**：如果你按 `userID` 或客户端 `IP` 建了一个 `map[string]*rate.Limiter` 做精细限流，**必须定期清理长时间不活跃的 Key**（如 `CleanupExpired` 或配合 LRU 缓存），否则黑客伪造 100 万个随机 IP 扫你接口，10 分钟就能把 Go 进程内存撑爆 OOM！

#### 3.2.3 集群级分布式限流：为什么多实例必须升级 Redis + Lua？

假设你在 `FlashFlow V2` 把 `order-api` 横向扩容到了 **5 个副本实例**，老板要求：“全站每秒最多放行 1000 单秒杀请求，且单个用户每秒最多点 3 次”。
- 如果每个实例各自配单机限流“每用户每秒 3 次”，黑客用轮询负载均衡打到 5 台机器，实际每秒就被放行了 `5 × 3 = 15` 次！
- 如果直接在 Go 代码里写 `GET tokens` → 计算 → `SET tokens`，回忆 [02 — 分布式一致性](./02-distributed-consistency-and-locks.md)，必然产生 **TOCTOU 并发竞态**，高并发下 100 个请求同时看到 `tokens = 1` 全部放行！

**生产唯一正解：Redis 单线程 + Lua 脚本原子执行令牌桶！** 看下面这段已在 `lab03` 中落地的完整脚本逻辑：

```lua
-- 核心节选自 lab03/internal/resilience/ratelimit.go
local key = KEYS[1]
local rate = tonumber(ARGV[1])      -- 每秒补充速率
local burst = tonumber(ARGV[2])     -- 桶最大容量
local requested = tonumber(ARGV[4]) -- 本次消耗令牌数（普通接口为 1；Stage 4 LLM TPM 限流可直接传 Token 数！）

-- 关键细节 1：用 Redis 自身时钟 redis.call("TIME")，彻底规避不同 Go 容器宿主机系统时间偏差！
local t = redis.call("TIME")
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local data = redis.call("HMGET", key, "tokens", "last_ms")
local tokens = tonumber(data[1])
local last_ms = tonumber(data[2])

if tokens == nil or last_ms == nil then
    tokens = burst
    last_ms = now_ms
else
    local elapsed_ms = math.max(0, now_ms - last_ms)
    tokens = math.min(burst, tokens + (elapsed_ms / 1000.0) * rate)
    last_ms = now_ms
end

local allowed = 0
local retry_after_ms = 0
if tokens >= requested then
    tokens = tokens - requested
    allowed = 1
else
    retry_after_ms = math.ceil(((requested - tokens) / rate) * 1000)
end

-- 关键细节 2：动态设置 TTL（桶从空补满时间的 2 倍，最低 60s），冷 Key 自动过期防 Redis 内存泄漏！
local ttl_sec = math.max(60, math.ceil(burst / rate) * 2)
redis.call("HMSET", key, "tokens", tokens, "last_ms", last_ms)
redis.call("EXPIRE", key, ttl_sec)
return {allowed, math.floor(tokens), retry_after_ms}
```

> **伏笔预告**：记住这个 `requested` 参数！到了 Stage 4 项目三 `AetherGate` 做 **LLM Gateway 的 TPM（Tokens Per Minute）限流** 时，这套 Lua 令牌桶几乎原封不动就能复用——只是把每次消耗从 `1` 换成预估的 `prompt_tokens`！

---

### 3.3 熔断器（Circuit Breaker）：三态状态机深度剖析

**通俗类比**：你家配电箱里的**空气开关（断路器）**。正常用电时开关闭合（`CLOSED`）；一旦空调短路电流暴涨，空气开关会在几毫秒内啪的一声**跳闸断开（`OPEN`）**——虽然空调暂时没电了，但避免了电线起火把整栋房子烧毁！过了一会儿电工修好后，轻轻试推一下开关（`HALF-OPEN`）：如果不跳闸说明修好了，恢复正常供电；如果还是短路，立刻再次跳闸！

在微服务里，**熔断器（Circuit Breaker）**保护的正是上游调用下游（如 `order-api` 调用 `inventory-rpc` 或外部支付接口）这条电路：

```mermaid
stateDiagram-v2
    [*] --> CLOSED: 初始闭合态（正常放行）

    CLOSED --> OPEN: 请求数 >= MinRequests<br/>且失败率 >= FailureRatio（如 50%）
    OPEN --> HALF_OPEN: 冷却期 OpenTimeout 到期<br/>（期间所有请求直接微秒级 Fail-Fast）
    HALF_OPEN --> CLOSED: 连续 HalfOpenMaxProbe 个<br/>试探探针全部成功（下游已恢复）
    HALF_OPEN --> OPEN: 任意 1 个试探探针失败<br/>（下游仍未恢复，重置冷却计时）
```

理解这 **4 个决定生死的调优参数**（完整线程安全实现见 [lab03/internal/resilience/breaker.go](./labs/lab03-resilience-and-observability/internal/resilience/breaker.go)）：
1. **`MinRequests`（最小统计样本数，如 `10` 或 `20`）**：
   - **为什么必须设？** 假设刚上线第 1 个请求偶发超时，失败率直接就是 `1 / 1 = 100%`！如果不设最小样本数，刚启动就会莫名其妙全站跳闸！
2. **`FailureRatio`（失败率阈值，如 `0.5`）**：
   - **架构铁律：什么算“失败”？** 只有**系统级故障**（5xx、网络超时、连接拒绝、gRPC `Unavailable`/`DeadlineExceeded`）才应计入熔断失败！**用户输错密码（401）、商品库存不足（业务码）、参数校验不通过（400）绝不能计入熔断失败**，否则一个恶意脚本狂发 400 请求就能把你的正常服务给“熔断打瘫”！
3. **`OpenTimeout`（断开态冷却期，如 `10s ~ 30s`）**：
   - 这段时间里请求**压根不走网络**，微秒级直接返回 `ErrCircuitOpen`（供调用方立刻走缓存降级或友好提示），让过载的下游有喘息恢复的机会。
4. **`HalfOpenMaxProbe`（半开态最大探针数，如 `2 ~ 5`）**：
   - 冷却期一到，如果一下放开全部 5000 QPS 涌向刚重启的下游，瞬间就会把下游二次打死！半开态只放行极少数探针请求（其余并发请求继续快速拒绝），直到探针全部成功才真正切回 `CLOSED`。

#### 核心实现里的 2 个 Go 并发精髓（摘自 `lab03/internal/resilience/breaker.go`）

```go
func (cb *CircuitBreaker) Execute(fn func() error) error {
	// 1. 仅在极短的入站检查阶段短暂加锁，绝不持锁执行 fn()！
	if err := cb.beforeRequest(); err != nil {
		return err
	}

	// 2. 防御性处理：如果 fn() 内部发生 panic，必须按失败记账并释放 halfOpenInFly 计数，
	//    否则半开态名额永久泄漏，熔断器永远卡死在 HALF-OPEN！
	panicked := true
	var callErr error
	defer func() {
		if panicked {
			cb.afterRequest(errors.New("panic inside circuit breaker"))
		}
	}()

	callErr = fn()
	panicked = false
	cb.afterRequest(callErr)
	return callErr
}
```

> **工业界选型提示**：自己写一遍状态机能 100% 吃透原理；真实生产中若需要更丰富的滚动时间窗口（Sliding Window）或回调钩子，推荐使用 Go 生态最经典、零外部依赖的 **`github.com/sony/gobreaker/v2`**，它的核心概念与我们上面手写的 `CircuitBreaker` 完全一脉相承！

---

### 3.4 `singleflight` 防缓存击穿：深挖生产三大隐蔽暗坑

在 [Stage 2B 04a — Redis 缓存模式](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md) 中，我们初步认识了用 `golang.org/x/sync/singleflight` 防**缓存击穿（热点 Key 过期瞬间惊群打爆 DB）**。今天我们把镜头拉到高并发显微镜下，看清为什么**裸写一行 `g.Do(key, fn)` 在生产环境依然会出严重线上事故！**

先看正常合并 vs **首请求取消连坐灾难**的时序对比：

```mermaid
sequenceDiagram
    participant U1 as 用户 A（首请求，50ms 后关掉网页）
    participant U2 as 用户 B..Z（99 个并发正常用户）
    participant SF as 裸 singleflight.Group
    participant DB as PostgreSQL（查询需 150ms）

    U1->>SF: Do("sku:4090", queryDB(ctxA))
    Note over SF: 放行 U1 去查 DB，并把 ctxA 传进了 DB！
    SF->>DB: SELECT ... (绑定了 ctxA)
    U2->>SF: 99 个请求到达，全部挂起搭顺风车等结果
    U1--xSF: 💥 50ms 时用户 A 切走页面，ctxA 被 Cancel！
    SF--xDB: DB 查询收到 ctxA 取消，立刻中断返回 context.Canceled！
    SF-->>U2: 💥 惨案！99 个无辜正常用户全部收到 500 报错！
```

**生产级 `SafeSingleflight` 三重护栏（详见 [lab03/internal/resilience/singleflight.go](./labs/lab03-resilience-and-observability/internal/resilience/singleflight.go)）**：
1. **护栏一：防“首请求取消连坐全员”**：
   - 用 **`s.group.DoChan(key, fn)`** 取代同步阻塞的 `Do`，让每个调用方用 `select { case <-ctx.Done(): ... case res := <-ch: ... }` 只为自己的超时负责；
   - 而在 `fn` 内部，用 Go 1.21+ 标准库 **`context.WithoutCancel(ctx)`** 剥离用户 A 的取消信号（同时保留 `trace_id` 等 Context Value！），再套上一层独立的后台兜底超时 `context.WithTimeout(..., 3*time.Second)`。这样用户 A 走了，其余 99 个正常用户依然稳稳拿到商品数据！
2. **护栏二：防“共享指针引发 Data Race”**：
   - `singleflight` 会把同一个返回值分发给 100 个协程！如果你返回的是 `*Product` 指针或包含可写 `slice/map` 的结构体指针，只要其中一个协程顺手改了 `prod.Price = 0` 或给切片 `append`，立刻触发全员串数据与致命 **Data Race**！
   - 解法：利用泛型约束返回**值类型结构体**（`SafeSingleflight[Product]`），或明确在取出时做深拷贝。
3. **护栏三：防“错误结果被短时复用”**：
   - 当那 1 次回源确实失败时，在 `fn` 返回前调用 **`s.group.Forget(key)`**，让紧随其后的新请求可以立刻重新触发一次健康回源，而不是继续领到失败结果。

---

### 3.5 指数退避 + Full Jitter：彻底消灭“重试风暴”

网络世界里，偶发一次 TCP 瞬断或容器滚动发布导致的 `503` 再正常不过。**适度重试（Retry）** 可以把接口可用性从 `99.9%` 拉升到 `99.99%`；但**糟糕的重试比不重试更致命！**

#### 3.5.1 什么是“重试风暴（Retry Storm）”？为什么必须加 Jitter？

假设数据库因为 GC 卡顿了 1 秒，导致这一秒内涌入的 **1,000 个请求全部超时失败**：
- **❌ 固定间隔或纯指数退避（无 Jitter）**：1,000 个协程同时算出来“等 `100ms` 后重试” → 100ms 后 1,000 个请求像整齐划一的军队**在同一毫秒再次齐刷刷撞向数据库** → 再次全军覆没 → 200ms 后又齐刷刷撞一次 → 数据库永远起不来！
- **✅ AWS 官方推荐 Full Jitter（全随机抖动）**：
  $$\text{sleep} = \text{random}\Big(0,\; \min\big(\text{MaxDelay},\; \text{BaseDelay} \times 2^{\text{attempt}-1}\big)\Big)$$
  每次重试的等待时长在 `[0, 当前退避上限]` 之间均匀随机分布，把原本高度同步的尖峰波浪彻底拍平为平稳细流！

```mermaid
flowchart LR
    subgraph Bad["❌ 无 Jitter 指数退避（齐步撞墙）"]
        B1["t=0ms: 1000 req 失败"] --> B2["t=100ms: 1000 req 同刻重砸 💥"]
        B2 --> B3["t=300ms: 1000 req 再次同刻重砸 💥"]
    end

    subgraph Good["✅ Full Jitter 指数退避（错峰削峰）"]
        G1["t=0ms: 1000 req 失败"] --> G2["t=1..100ms 随机分散重试<br/>每 10ms 仅约 100 req，平稳恢复 ✅"]
    end

    style Bad fill:#fce8e6,stroke:#d93025
    style Good fill:#e6f4ea,stroke:#1e8e3e
```

#### 3.5.2 生产重试四条红线（少守一条都是线上事故）

1. **只重试幂等操作**：`GET` 查询、带唯一 `Idempotency-Key` 的下单/扣库存才能重试！对非幂等的“直接扣余额接口”自动重试 = 给用户扣 3 次钱！
2. **显式错误白名单（绝不重试 4xx / 业务错误）**：只重试临时故障（网络超时、连接重置、HTTP `429/502/503/504`、gRPC `Unavailable`）；对于 `400/401/403/404` 或库存不足等永久错误（`Permanent(err)`），重试 100 次结果也是错，必须立刻终止。
3. **等待期间必须感知 `ctx.Done()`**：严禁在重试循环里写 `time.Sleep(delay)`！必须用 `time.NewTimer(delay)` + `select { case <-ctx.Done(): ... case <-timer.C: }`，确保上游超时取消时立刻止损撤退（完整代码见 [lab03/internal/resilience/retry.go](./labs/lab03-resilience-and-observability/internal/resilience/retry.go)）。
4. **控制重试放大与单层重试原则（Retry Amplification）**：
   - 假设调用链有 3 层：`API Gateway → Order Service → Inventory Service`，**每一层都配了重试 3 次**！一旦最底层 `Inventory` 故障，上游 1 个请求就会被放大成 $3 \times 3 \times 3 = 27$ 倍甚至 $4^3 = 64$ 倍流量，瞬间酿成核爆级雪崩！
   - **架构铁律**：尽量只在**最靠近叶子节点的客户端或明确约定的一层**重试；若服务间有重度重试需求，需引入**重试预算（Retry Budget）**——规定重试流量不得超过正常请求总量的 `10%~20%`。

---

### 3.6 `errgroup` 并发扇出（Fan-out）与强弱依赖降级

电商商品详情页（或 AI Agent 聚合多个数据源）往往需要同时查 3 个下游：商品基础信息（`80ms`）+ 实时库存（`60ms`）+ 猜你喜欢推荐（`90ms`）。

```mermaid
flowchart LR
    subgraph Serial["❌ 串行调用：总 RT = 80 + 60 + 90 = 230ms"]
        S1["商品信息 80ms"] --> S2["实时库存 60ms"] --> S3["推荐列表 90ms"]
    end

    subgraph Fanout["✅ errgroup 并发扇出：总 RT ≈ max(80, 60, 90) = 90ms（提速 2.5 倍！）"]
        F0["入口 Handler"] --> F1["强依赖：商品信息 80ms"]
        F0 --> F2["强依赖：实时库存 60ms"]
        F0 --> F3["弱依赖：推荐列表 90ms<br/>（失败降级为空列表，不拖垮主流程）"]
        F1 --> Merge["汇总返回"]
        F2 --> Merge
        F3 --> Merge
    end

    style Serial fill:#fef7e0,stroke:#f9ab00
    style Fanout fill:#e6f4ea,stroke:#1e8e3e
```

使用 `golang.org/x/sync/errgroup` 的 **3 条生产铁律**（详见 [lab03/internal/resilience/fanout.go](./labs/lab03-resilience-and-observability/internal/resilience/fanout.go)）：
1. **区分强依赖与弱依赖**：
   - **强依赖**（如商品基础信息、库存）：直接 `return err`，`errgroup.WithContext` 立刻取消 `gctx`，让其他在途协程马上撤退（Fail-Fast），不浪费一毫秒算力；
   - **弱依赖**（如推荐栏、广告位、非核心埋点）：**在协程内部消化错误，记录告警日志并填充安全默认值（如空切片 `[]string{}`），最后 `return nil`！** 绝不能让推荐引擎宕机把核心商品详情页搞成 500！
2. **批量动态扇出必须调用 `g.SetLimit(N)`**：如果是遍历一个长度为 `500` 的 SKU 列表并发查库，不设并发度上限等于瞬间开 500 个协程打爆 DB 连接池。
3. **每个协程只写自己的专属槽位/变量，消灭锁竞争**：如果扇出固定 3 个任务，各自写入独立局部变量 `name/stock/recs`；如果是切片批量任务，提前 `results := make([]Res, len(ids))`，第 `i` 个协程只写 `results[i]`——等 `g.Wait()` 返回后主协程统一读取，**天然满足 Happens-Before，零锁且 100% 通过 `-race`！**

---

### 3.7 终极全景：五大防线的正确嵌套顺序！

把这些组件拼在一起时，**嵌套顺序放反了会导致严重事故！** 请牢记下面这张**标准洋葱防线顺序图**：

```mermaid
flowchart LR
    Req["入站请求"] --> RL["① 入口限流<br/>(Rate Limit / 429)"]
    RL --> Timeout["② 总体超时 Budget<br/>(context.WithTimeout)"]
    Timeout --> SF["③ 热点单飞合并<br/>(SafeSingleflight)"]
    SF --> Retry["④ 退避重试<br/>(外层：仅幂等 + Jitter)"]
    Retry --> CB["⑤ 熔断器<br/>(内层：每次尝试受熔断保护)"]
    CB --> Down["⑥ 下游调用<br/>(gRPC / HTTP / DB)"]

    style RL fill:#e8f0fe,stroke:#1967d2
    style Timeout fill:#e8f0fe,stroke:#1967d2
    style SF fill:#e6f4ea,stroke:#1e8e3e
    style Retry fill:#fef7e0,stroke:#f9ab00
    style CB fill:#fce8e6,stroke:#d93025
```

**为什么 Retry 通常在 Circuit Breaker 外层（且重试判定须把 `ErrCircuitOpen` 视为不可重试永久错误）？**
- 设想每次重试都会经过内层熔断器记账：如果下游彻底挂了，第 1 次尝试失败把熔断器打到 `OPEN` 态 → 外层重试逻辑如果识别出 `errors.Is(err, ErrCircuitOpen)` 立刻停止重试（视为不可重试），就不会再白白浪费时间和重试次数去撞一堵已经合闸的墙！
- 反过来，如果把熔断器放在最外层而重试藏在熔断器里面，1 次外部调用内部悄悄重试 4 次耗时 8 秒才报 1 次失败，熔断器根本感知不到真实的高频失败率，且等它跳闸时上游连接早就被拖死了！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：把业务 `4xx` 错也算进熔断器失败率（被异常流量“借刀杀人”）
- **❌ 错误写法**：
  ```go
  err := cb.Execute(func() error {
      return callInventoryRPC(ctx, skuID) // 包含 ErrInsufficientStock / ErrInvalidSKU
  })
  ```
  恶意爬虫批量传非法 `skuID` 触发大量 `404/400`，失败率冲到 90%，熔断器直接跳闸，把所有正常付费用户全拒之门外！
- **✅ 正确写法**：
  ```go
  var bizErr error
  err := cb.Execute(func() error {
      e := callInventoryRPC(ctx, skuID)
      // 只有 5xx / 网络超时 / 系统故障才返回给熔断器记账；正常业务拒绝不触发熔断！
      if isBusinessError(e) {
          bizErr = e
          return nil
      }
      return e
  })
  if err == nil {
      err = bizErr
  }
  ```

### 坑 2：重试等待时裸写 `time.Sleep(backoff)` 无视 `ctx.Done()`
- **❌ 错误写法**：
  ```go
  for i := 0; i < 4; i++ {
      if err := doCall(ctx); err == nil { return nil }
      time.Sleep(time.Duration(1<<i) * time.Second) // 💥 即使客户端早已断连取消，协程仍傻睡 15 秒！
  }
  ```
- **✅ 正确写法**：使用 `time.NewTimer(jitterDelay)` 配合 `select { case <-ctx.Done(): ... case <-timer.C: }`（详见 `lab03/internal/resilience/retry.go`）。

### 坑 3：持锁执行下游调用卡死整个熔断器或限流器
- **❌ 错误写法**：
  ```go
  cb.mu.Lock()
  defer cb.mu.Unlock()
  err := fn() // 💥 慢下游耗时 3 秒，导致全进程上千个并发协程全卡在这把锁上彻底串行化！
  ```
- **✅ 正确写法**：严格拆分为 `beforeRequest()`（微秒级持锁检查状态）→ **无锁执行 `fn()`** → `afterRequest(err)`（微秒级持锁记账与切状态）。

### 坑 4：裸写 `singleflight.Do` 透传请求 `ctx` + 返回可变指针
- **❌ 错误写法**：
  ```go
  v, err, _ := g.Do(key, func() (any, error) {
      return repo.GetProduct(ctx, id) // 💥 1. 首请求取消连坐全员；2. 返回 *Product 共享指针极易 Data Race！
  })
  ```
- **✅ 正确写法**：封装 `SafeSingleflight[Product]`（`DoChan` + `context.WithoutCancel(ctx)` 叠加独立超时 + 返回值类型结构体拷贝 + 失败时 `Forget`）。

### 坑 5：在 `errgroup` 中把弱依赖错误直接 `return err`
- **❌ 错误写法**：
  ```go
  g.Go(func() error {
      recs, err = deps.FetchRecommendations(gctx, skuID)
      return err // 💥 非核心推荐服务偶发超时，直接取消整个 gctx，让核心商品详情页返回 500！
  })
  ```
- **✅ 正确写法**：弱依赖协程内部捕获错误、打告警日志、降级赋值空切片 `[]string{}`，然后 `return nil`。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：高可用模式选型 Trade-off

| 容错手段 | 解决的核心痛点 | 引入的代价与边界（什么时候别乱用？） |
| :--- | :--- | :--- |
| **单机令牌桶** | 零外部依赖、纳秒级保护本机不过载 | 集群扩缩容时总配额会线性放大；按 IP/User 建表须防内存泄漏 |
| **Redis + Lua 分布式限流** | 精确控制全集群全局配额（秒杀/API 计费） | 每次请求多 1 次 Redis 网络 RTT；Redis 故障时须决定 **Fail-Open（放行保业务）** 还是 **Fail-Close（拒绝保安全）** |
| **熔断器（Circuit Breaker）** | 下游持续故障时快速止损，阻断级联雪崩 | 若未隔离业务 4xx 错误或 `MinRequests` 过小，容易误跳闸导致“自杀式停服” |
| **`singleflight`** | 单进程内把高并发热点回源合并为 1 次 | 仅限**单机进程内**合并（10 台实例最多合并为 10 次回源，对 DB 已极安全）；不适合每个请求参数都不同的非热点查询 |
| **指数退避 + Jitter 重试** | 抚平瞬时网络抖动与发版闪断 | **非幂等写接口严禁使用**；会拉长最坏情况下的 P99 尾延迟；多层叠加会产生指数级重试放大 |

### 5.2 AI 生成代码审查哨兵

> 当你让 AI 编写 Go 限流、熔断、重试或并发聚合代码时，**AI 最容易踩中以下 5 个隐蔽雷区，Review 时必须逐项扫描**：
> 1. **限流 Map 无限增长**：AI 写按 IP/UserID 限流的中间件时，90% 只写 `mu.Lock(); limiters[ip] = rate.NewLimiter(...)`，**绝不写定期淘汰/LRU 清理逻辑**，上线几周必定 OOM！
> 2. **Redis 限流写成两步非原子命令**：AI 经常用 `INCR` + `EXPIRE` 两条分开的命令（中间崩溃导致 Key 永不过期变成永久封号），或 `GET` 再 `SET`（并发超发），必须强制要求使用 **单条 Redis Lua 脚本（`redis.NewScript`）**。
> 3. **重试不加 Jitter、用 `time.Sleep`、不对错误分类**：看到 `time.Sleep` 出现在 `for attempt` 循环里，或未区分 4xx/5xx/非幂等操作，直接打回重写！
> 4. **熔断器没过滤业务错误或未处理 `panic`**：检查熔断回调是否把 400/库存不足算作失败，以及 `fn()` 发生 `panic` 时半开计数会不会泄漏。
> 5. **`singleflight` 裸透传请求 `ctx`**：看到 `sf.Do(key, func() { return db.Query(ctx) })` 立刻拉响警报，要求改用 `DoChan` + `context.WithoutCancel(ctx)` + 独立超时 + 值拷贝。

---

## 6. 动手实验（Hands-on）

本篇所有核心模式均已在 **[Mini-Lab 3 (`lab03-resilience-and-observability`)](./labs/lab03-resilience-and-observability/README.md)** 中实现为完整可运行、无 Docker 依赖即可验证的 Go 代码与 `-race` 单元测试。

### 操作步骤（Windows PowerShell）

1. **运行全量静态检查与 `-race` 竞态单元测试**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab03-resilience-and-observability
   go vet ./...
   go test -v -race ./internal/resilience/...
   ```
2. **一键运行五大高可用模式可视化演示**：
   ```powershell
   go run ./cmd/resilience-demo
   ```

### 预期输出 / 验收标准
- `go test -v -race ./internal/resilience/...` 全部 `PASS`，零竞态警告；
- `resilience-demo` 依次清晰打印：
  1. 令牌桶前 3 个瞬时请求 `allowed=true`，第 4~5 个 `allowed=false`；
  2. 熔断器完整打印 `CLOSED -> OPEN -> HALF-OPEN -> CLOSED` 状态跃迁，且熔断期微秒级返回 `circuit breaker is open`；
  3. 50 个并发请求中首请求 15ms 主动取消，但其余 49 个全部成功且实际回源 DB 仅 **1 次**（拦截率 98.0%）；
  4. Full Jitter 重试第 3 次成功；
  5. `errgroup` 并发扇出耗时从约 `230ms` 降至约 `90ms`，且推荐服务 504 时自动降级、商品主数据完好返回。

---

## 7. 思考题与自测（Check Your Understanding）

1. **架构权衡题（Redis 限流故障降级）**：你的 `FlashFlow` 秒杀入口接入了 Redis + Lua 分布式令牌桶限流。某天凌晨 Redis 实例突发网络抖动超时 2 秒，此时限流中间件面对 `redis.Err` 应该选择 **Fail-Open（放行流量，回退到本机单机限流兜底）** 还是 **Fail-Close（直接拒绝所有用户）**？如果这是**银行转账风控限流**，答案会变化吗？
2. **排障推演题（重试风暴计算）**：某电商链路为 `BFF → OrderSvc → InventorySvc → PG`。工程师好心在 BFF、OrderSvc、InventorySvc 三个调用点**各自**加了“失败重试 3 次（总计最多调用 4 次）”。如果某秒 PG 抖动导致所有请求超时，上游 1 个用户请求最多会被放大成多少次打向 PG 的请求？该如何治理？
3. **并发深度题（`singleflight` 慢尾拖累）**：在 `SafeSingleflight` 中，如果后台那 1 次回源因为数据库死锁卡了整整 2.5 秒，而期间涌入了 500 个请求，每个请求自己的 `ctx` 超时都是 200ms。按照我们的 `DoChan + select` 实现，这 500 个请求的实际表现是什么？如果此时你想主动放弃这次卡死的回源让下一波请求换条路径重查，可以借助什么方法？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **Redis 限流 Fail-Open vs Fail-Close 权衡**：
   - **普通电商读接口/常规业务入口**：优先 **Fail-Open + 本机单机令牌桶降级兜底**！不能因为一个辅助限流组件（Redis）闪断，就把整个核心交易系统彻底停摆；切到本地 `x/time/rate`（按集群平均配额设保守阈值）既保住了业务可用性，又守住了单机不过载底线。
   - **高危资金转账/防薅羊毛/LLM 付费配额严控场景**：倾向 **Fail-Close（或极小保守本机配额）**，因为一旦放开可能造成直接资金损失或巨额大模型账单被刷爆。核心原则永远是：**比较“误拒绝正常用户”与“放任流量击穿”哪一个业务代价更不可承受！**
2. **重试放大与治理**：
   - 1 个请求 → BFF 调 4 次 OrderSvc → 每次调 4 次 InventorySvc → 每次调 4 次 PG = **$4 \times 4 \times 4 = 64$ 倍流量核爆**！
   - **治理方案**：① 遵循**单层重试原则**（只在最底层幂等叶子调用或最外层重试，严禁逐层叠加）；② 跨服务严格传递 **Context Deadline（剩余超时预算）**——剩余时间已不足一次 RPC 时直接放弃重试；③ 引入**客户端重试预算（Retry Budget）**与熔断器联动，大面积失败时直接熔断停止重试。
3. **`singleflight` 慢尾表现与 `Forget`**：
   - 凭借 `DoChan + select`，那 500 个请求各自满 200ms 就会体面返回 `context.DeadlineExceeded` 释放前端连接，不会被卡死 2.5 秒；但缺点是这 2.5 秒内新来的请求依然会搭上这趟“慢车”。
   - 若监控到某次后台回源耗时已异常超过阈值（或失败），可结合超时定时或显式调用 **`group.Forget(key)`** 把当前正在慢跑的 key 从映射表摘除，让后续新请求开启一次全新的健康回源（同时配合独立 `loadTimeout` 兜底终止旧回源，避免无限堆积后台协程）。

</details>
