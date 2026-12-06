# 08 — `context.Context` 全链路取消与防 Goroutine 泄漏铁律

> **所属阶段**：Stage 1B（并发编程核心）  
> **建议学习时长**：2.5 ~ 3 小时  
> **前置阅读**：[07 — 共享内存竞态、`sync` 原语全家桶与 Go 内存模型](./07-sync-primitives-and-memory-model.md)  
> **下一阶段**：Stage 1C — 测试、运行时与性能调优（`09-testing-benchmark-fuzzing.md`）

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够将前端 `AbortController` / `AbortSignal` 心智完整迁移到 Go 的 **`context.Context` 树形取消模型**，准确说出父子 Context 之间“单向级联取消”和“超时取紧”的底层传播规则。
- [ ] 能够熟练运用 **`WithCancel`、`WithCancelCause`、`WithTimeout`、`WithDeadline`、`WithValue` 与 `WithoutCancel`**，并能从源码引用关系层面解释“为什么永远不能省略 `defer cancel()`”。
- [ ] 能够严守 `context.WithValue` 的架构边界（自定义未导出 Key 类型 + 仅存跨边界请求元数据），彻底杜绝把 Context 当万能参数包或把 `ctx` 塞进 Struct 字段的反模式。
- [ ] 能够把**防 Goroutine 泄漏的 5 条黄金法则**落地到真实工程代码中，并在 Mini-Lab 3 里通过自动化测试验证上游取消/超时后残余 Goroutine 为零。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：你在前端写过 `const ac = new AbortController(); fetch(url, { signal: ac.signal })`——用户切走页面时调一下 `ac.abort()` 就能立刻掐断正在飞行的 HTTP 请求。Go 的 **`context.Context`** 就是服务端世界的**超级加强版 `AbortSignal` + 请求级链路上下文**：它不仅能取消一条 HTTP 调用，而是像一棵**自顶向下的生命树**，从网关入口一路传进 Service、数据库查询、Redis、gRPC 下游、乃至你启动的每一个子 Goroutine；只要顶层一断电，整棵调用树上的所有耗时工作瞬间协同止损！

| 生命周期管理维度 | TypeScript / JavaScript | Python | Go（`context.Context` 心智） |
| :--- | :--- | :--- | :--- |
| **取消信号原语** | `AbortController` / `AbortSignal` | `asyncio.Task.cancel()` / `CancelledError` | **统一标准接口 `context.Context`**（底层取消广播就是 `06a` 学过的 `<-chan struct{}`！） |
| **超时控制** | `AbortSignal.timeout(3000)` | `asyncio.timeout(3.0)` | **`context.WithTimeout(parent, 3*time.Second)`**（天然向整条下游链路传递剩余预算！） |
| **请求级透传元数据** | AsyncLocalStorage（Node.js） | `contextvars.ContextVar` | **`context.WithValue(parent, key, val)`**（不可变链式查找，天然并发安全） |
| **生态统一程度** | 仅部分库支持 `signal` 参数 | 同步库与异步库割裂 | **全生态 100% 强制统一**：标准库 `net/http`、`database/sql`、`pgx`、`go-redis`、gRPC 全部约定第一个参数为 `ctx context.Context` |

---

## 3. 核心原理深度剖析

### 3.1 为什么生产级 Go 函数几乎都要把 `ctx context.Context` 放在第一位？

想象一个真实后端场景：
- 浏览器向你的 Go 后端发起了一个报表导出接口（或向你 Stage 4 的 AI 网关发起了一个大语言模型流式问答请求）；
- 请求进入网关后，扇出调用了 2 个数据库慢查询 + 1 个收费的大模型 API；
- 过了 **0.3 秒**，用户觉得太慢，直接关掉了浏览器标签页！

如果没有 `context.Context` 贯穿整条链路：你的后端丝毫不知情，依然傻傻把 2 个 5 秒的慢 SQL 查完、把昂贵的 LLM Token 全生成完，最后往一个已经断开的 TCP Socket 里写数据时才发现对方早走了——**白白烧光 CPU、数据库连接池和真金白银的 API 费用！**

在 `06b` 里，我们曾手写过一个 `done <-chan struct{}` 来通知下游协程撤退。Go 标准库把这套模式进一步升华，沉淀为仅有 **4 个方法** 的极简接口——**`context.Context`**：

```go
type Context interface {
    // 1. 返回该 Context 的截止时间（若未设置超时/截止时间，ok 为 false）
    Deadline() (deadline time.Time, ok bool)

    // 2. 返回一个只读信号通道：Context 被取消或超时时，该通道会被 close() 瞬间广播给所有监听者！
    //    看！它的类型正是我们在 06a/06b 亲手练熟的 <-chan struct{}！
    Done() <-chan struct{}

    // 3. 在 Done() 关闭前返回 nil；关闭后返回具体原因：
    //    context.Canceled（被主动取消）或 context.DeadlineExceeded（超时到期）
    Err() error

    // 4. 按 Key 读取挂载在请求链路上的不可变元数据（只读，绝不修改）
    Value(key any) any
}
```

---

### 3.2 不可变树形结构（Context Tree）与 3 条核心传播规则

`context.Context` 的所有派生函数都采用**不可变父子派生模式**：你永远不会“修改”一个已有的 `ctx`，而是基于父 `parentCtx` 派生出一个新的子 `childCtx`，从而自然长出一棵 **Context 树**：

```mermaid
flowchart TD
    Root["根节点: context.Background()<br/>（永不取消、无超时、无值）"]
    Req["HTTP 请求级 ctxReq<br/>WithValue(Root, traceID='tr-9527')<br/>+ WithTimeout(5s)"]
    DB["子任务 A: ctxDB<br/>WithTimeout(ctxReq, 2s)<br/>（独立 2s 超时）"]
    RPC["子任务 B: ctxRPC<br/>WithCancel(ctxReq)"]
    Sub["孙任务 B1: ctxSub<br/>WithTimeout(ctxRPC, 10s)<br/>（实际受 ctxReq 5s 限制！）"]
    Audit["脱钩异步审计: ctxAudit<br/>WithTimeout(WithoutCancel(ctxReq), 3s)<br/>（保留 traceID，但绝不随 HTTP 结束而被杀！）"]

    Root --> Req
    Req --> DB
    Req --> RPC
    RPC --> Sub
    Req -. "WithoutCancel 切断取消传播" .-> Audit
```

请将这 **3 条树形传播铁律** 刻进大脑：
1. **单向向下级联取消（父杀子，子绝不杀父）**：
   - 当 `ctxReq` 超时或被取消时，`ctxDB`、`ctxRPC`、`ctxSub` 的 `Done()` 通道会在**同一微秒内全部关闭**！
   - 当你手动调用 `cancelRPC()` 取消 `ctxRPC` 时，只有 `ctxRPC` 和它的孙子 `ctxSub` 会取消；**父节点 `ctxReq` 和兄弟节点 `ctxDB` 丝毫不受影响！**
2. **超时取紧（Deadline 只能更短，不能更长）**：
   - 假如父节点 `ctxReq` 还有 5 秒到期，你基于它派生 `WithTimeout(ctxReq, 10*time.Second)`——子 Context **绝不可能**续命到 10 秒！它在第 5 秒就会随父节点一起超时。
3. **绝对并发安全**：
   - 同一个 `ctx` 可以放心地同时传给 100 个并发 Goroutine 读取 `<-ctx.Done()` 和 `ctx.Value()`，没有任何 Data Race。

---

### 3.3 六大核心函数全精讲（含 Go 1.20/1.21 现代利器）

#### 1. 两个起点：`context.Background()` vs `context.TODO()`
- **`context.Background()`**：用在程序真正的“最顶层入口”——`main()`、`init()`、顶级 HTTP/gRPC 请求入口、顶层单元测试中；
- **`context.TODO()`**：底层和 `Background()` 一模一样，语义上是给阅读者和静态分析工具留的标记：“这里将来应该从上游透传 `ctx`，目前重构过渡期暂时占位”。

#### 2. 主动取消：`WithCancel` 与 Go 1.20+ `WithCancelCause`
```go
// 基础版：ctx.Err() 只能拿到通用的 context.Canceled
ctx, cancel := context.WithCancel(parentCtx)
defer cancel() // 无论函数如何返回，必须调用 cancel 释放树上节点！

// 进阶生产版（Go 1.20+）：能把真实的“作案原因”透传给整棵下游树！
var ErrClientGone = errors.New("client closed connection early")
ctx2, cancelCause := context.WithCancelCause(parentCtx)
defer cancelCause(nil)

// 触发取消时传入自定义原因：
cancelCause(ErrClientGone)
// 下游调用 context.Cause(ctx2) 拿到的是 ErrClientGone，而 ctx2.Err() 依然兼容返回 context.Canceled！
```

#### 3. 预算控制：`WithTimeout` 与 `WithDeadline`
- `WithTimeout(parent, 500*time.Millisecond)` 本质上就是 `WithDeadline(parent, time.Now().Add(500*time.Millisecond))` 的语法糖。
- **为什么明明设了超时，下一行却依然“必须”写 `defer cancel()`？（面试高频必考！）**
  - 当你创建 `childCtx, cancel := context.WithTimeout(parentCtx, 10*time.Second)` 时，父 `parentCtx` 内部维护了一个 `children map` 把 `childCtx` 挂在了自己名下，同时运行时启动了一个 10 秒后才触发的底层 `time.Timer`。
  - 假设你的数据库查询只花了 **5 毫秒** 就成功返回了！如果你**没写 `defer cancel()`**，这个 `childCtx` 和它的 `Timer` 就会像藤壶一样死死挂在 `parentCtx` 上整整 **10 秒钟** 无法被 GC 回收！如果 `parentCtx` 是一个常驻后台长生命周期 Context（如服务器全局 `rootCtx`），每次请求都漏掉 `defer cancel()` 就会导致内存一路狂飙直到 **OOM**！
  - 而写了 `defer cancel()`（且 `cancel()` 幂等，多调几次完全安全），5 毫秒业务一结束，`childCtx` 立刻从父树上摘除并停掉底层 Timer，零泄漏！

#### 4. 请求元数据：`WithValue` 的严格安全写法
如果直接写 `context.WithValue(ctx, "trace_id", "abc")`，一旦你引入的第三方库也碰巧用字符串 `"trace_id"` 往 `ctx` 里塞值，就会发生惨烈的**静默覆盖碰撞**！
- **✅ Go 社区唯一标准防碰撞写法（未导出自定义类型 Key + 强类型辅助函数）**：
  ```go
  // 使用未导出的空结构体类型作为 Key：别的包绝对不可能构造出同一个类型的值，从编译器层面 100% 杜绝 Key 冲突！
  type traceIDKey struct{}

  func WithTraceID(ctx context.Context, traceID string) context.Context {
      return context.WithValue(ctx, traceIDKey{}, traceID)
  }

  func TraceIDFromContext(ctx context.Context) (string, bool) {
      id, ok := ctx.Value(traceIDKey{}).(string)
      return id, ok
  }
  ```

#### 5. Go 1.21+ 后端救星：`context.WithoutCancel`（脱钩异步任务的唯一优雅解）
思考一个每位 Go 后端必遇的场景：用户下单成功，HTTP 接口准备把 `200 OK` 立刻返回给前端，同时希望在后台异步发一条带 `TraceID` 的审计日志到下游。
- 如果你直接把 HTTP 请求的 `reqCtx` 传给后台协程：`go sendAuditLog(reqCtx)` → 下一毫秒 HTTP 响应发完，Go `net/http` 自动取消 `reqCtx`，你的后台审计日志瞬间全部报错 `context canceled` 丢光！
- 如果你改传 `context.Background()`：虽然不会被取消，但链路上的 `TraceID`、租户 ID 等全部丢失，线上无法通过 TraceID 串联日志！
- **✅ Go 1.21+ 教科书级完美方案**：
  ```go
  // 1. WithoutCancel：完整继承 reqCtx 里的 TraceID 等 Value，但切断上游 HTTP 结束时的取消传播！
  // 2. 紧接着再套一层独立的 WithTimeout(3s)，防止这个脱钩异步任务永远卡死！
  detachedCtx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), 3*time.Second)
  go func() {
      defer cancel()
      sendAuditLog(detachedCtx) // 既能拿到 TraceID，又不会被 HTTP 结束误杀，还有 3 秒兜底超时！
  }()
  ```

---

### 3.4 防止 Goroutine 泄漏的 5 条黄金法则

在真实的 Go 生产事故里，**Goroutine 泄漏（内存缓慢持续爬升，几天后 OOM 重启）** 稳居故障榜前三。只要在日常开发和 Code Review 中死守下面 **5 条铁律**，你可以消灭 99% 的泄漏隐患：

1. **法则 1（出生即定死期）**：敲下 `go func()` 之前，必须能用一句话回答：“这个协程会在什么条件下退出？” 如果答不上来，绝对不准写这行 `go`。
2. **法则 2（`ctx` 第一参数、永不入 Struct）**：所有可能阻塞、调外部 IO 或起后台协程的函数，统一签名 `func DoSomething(ctx context.Context, ...)`；绝不把 `ctx` 藏在 `struct` 字段里。
3. **法则 3（逢阻塞必 `select <-ctx.Done()`）**：任何 Channel 发送/接收、`time.Ticker` 周期轮询、重试等待（不要写死 `time.Sleep(5 * time.Second)`，改成 `select { case <-ctx.Done(): return ctx.Err(); case <-timer.C: }`！），都必须能被 `ctx.Done()` 瞬间打断。
4. **法则 4（派生必配 `defer cancel()`）**：凡是调用 `WithCancel` / `WithCancelCause` / `WithTimeout` / `WithDeadline`，紧跟下一行就是 `defer cancel()`。
5. **法则 5（单测兜底守门）**：在涉及后台协程与取消逻辑的单元测试末尾，使用 `runtime.NumGoroutine()`（或生产常用库 `go.uber.org/goleak`）校验取消后 Goroutine 数量回落至基线，把防泄漏写进自动化测试！

---

### 3.5 完整可运行代码剖析：用 `Context` 优雅掌控 LRU Cache 的后台过期清理协程

在 Mini-Lab 3（[lab03-concurrent-lru/lru_safe.go](./labs/lab03-concurrent-lru/lru_safe.go)）中，我们给并发安全的 `SafeLRU` 加上了 **TTL（Time-To-Live，条目过期时间）**，并提供了一个按周期主动扫描清理过期条目的后台巡检协程（Janitor）。看 `Context` 如何把它的生命周期管理得滴水不漏：

```go
// StartJanitor 启动一个后台定时清理协程，周期性清除已过期的缓存条目。
// 生命周期完全由外部传入的 ctx 掌控：只要调用方 cancel() 或服务优雅停机，协程立刻停止并安全退出。
func (c *SafeLRU[K, V]) StartJanitor(ctx context.Context, interval time.Duration) <-chan struct{} {
	stopped := make(chan struct{})
	if interval <= 0 {
		close(stopped)
		return stopped
	}

	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop() // 退出时务必释放定时器！

		for {
			select {
			case <-ctx.Done():
				// 收到上游取消/停机信号，优雅收工，绝不泄漏！
				return
			case <-ticker.C:
				c.PurgeExpired()
			}
		}
	}()

	return stopped
}
```
注意这个设计的精妙之处：
- 返回一个 `stopped <-chan struct{}` 确认通道：当服务优雅停机时，调用方先 `cancel()`，再 `<-stopped`，就能 **100% 确定**后台清理协程已经完全退出，绝不会出现“进程退出时清理协程还在半路”的竞态！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：把 `context.Context` 塞进结构体字段里复用
- **❌ 错误写法（官方文档明令禁止的反模式）**：
  ```go
  type OrderService struct {
      ctx context.Context // ❌ 灾难！Service 是全局单例，而 ctx 是单次 HTTP 请求的生命线！
      db  *sql.DB
  }
  ```
  - **后果**：请求 A 创建或注入了 `ctxA`；请求 A 结束取消 `ctxA` 后，请求 B 进来调用 `OrderService` 时发现所有操作全报 `context canceled`！
- **✅ 正确写法**：
  - `OrderService` 只持有长期依赖（如 `db`），每次方法调用把当次请求的 `ctx` 作为**第一个显式参数**传入：`func (s *OrderService) CreateOrder(ctx context.Context, req CreateReq) error`。

### 坑 2：把 `context.WithValue` 当成隐藏参数传递器（破坏类型安全）
- **❌ 错误写法**：
  ```go
  // ❌ 把业务核心必填参数 userID、amount 全塞进 Context，函数签名完全看不出它依赖什么！
  ctx = context.WithValue(ctx, "amount", 99.5)
  ctx = context.WithValue(ctx, "coupon", "VIP888")
  processPayment(ctx)
  ```
- **✅ 正确写法**：
  - **业务参数永远老老实实写在函数参数列表里**；`WithValue` **只允许存放跨越 API/进程边界的只读请求元数据**（如 `TraceID`、`RequestID`、已鉴权的用户身份、灰度流量标签）。

### 坑 3：重试等待时写死 `time.Sleep`，导致 `ctx` 取消后白白傻等 30 秒
- **❌ 错误写法**：
  ```go
  for attempt := 1; attempt <= 5; attempt++ {
      if err := callDownstream(ctx); err == nil {
          return nil
      }
      // 💥 哪怕用户 10ms 前已经取消了请求，协程依然在这里硬睡 5 秒无法退出！
      time.Sleep(5 * time.Second)
  }
  ```
- **✅ 正确写法（可中断睡眠 `SleepWithContext`）**：
  ```go
  func sleepWithContext(ctx context.Context, d time.Duration) error {
      timer := time.NewTimer(d)
      defer timer.Stop()
      select {
      case <-ctx.Done():
          return ctx.Err() // 收到取消瞬间醒来撤退！
      case <-timer.C:
          return nil
      }
  }
  ```

### 坑 4：传 `nil` 作为 `context.Context` 参数
- **❌ 错误写法**：`fetchUser(nil, 42)` → 下游任何代码调用 `ctx.Done()` 直接空指针 `panic`！
- **✅ 正确写法**：不知道传什么时永远传 **`context.TODO()`**，单元测试用 **`context.Background()`**（Go 1.24+ 的测试还新增了自动随测试结束取消的 **`t.Context()`**！），绝对不要传 `nil`。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 `context.WithValue` 允许放 vs 绝对禁止放清单

| 类别 | 具体例子 | 是否适合放入 `context.WithValue` |
| :--- | :--- | :--- |
| **跨层观测与链路追踪** | `TraceID`、`SpanID`、`RequestID`、客户端 IP | ✅ 非常适合（每一层日志与下游 RPC 都需要透传） |
| **请求级身份与租户隔离** | 已通过中间件校验的 `AuthClaims`、`TenantID` | ✅ 适合（须用未导出 Key 类型 + 强类型 Getter 封装） |
| **核心业务输入参数** | `orderID`、`amount`、`pageSize` | ❌ **绝对禁止**（必须作为显式函数参数，由编译器做强类型检查） |
| **长生命周期基础依赖** | `*sql.DB`、`*redis.Client`、`*slog.Logger` 配置 | ❌ **绝对禁止**（应通过结构体字段构造函数依赖注入） |

### 5.2 AI 生成代码审查哨兵
> 当 AI 帮你生成带 `context.Context` 的 Go 服务端代码时，请紧盯这 **3 个最高发隐患**：
> 1. **忽略 `cancel` 返回值或漏写 `defer cancel()`**：AI 写示例时经常写出 `ctx, _ := context.WithTimeout(...)`（直接用 `_` 扔掉 `cancel`！）。上线后直接造成父 Context 引用挂靠与 Timer 泄漏，而且 `go vet`（`lostcancel` 检查器）会直接报红灯！
> 2. **HTTP Handler 里直接 `go asyncTask(r.Context())`**：AI 几乎每次都会把 HTTP 请求的 `r.Context()` 原样塞进异步后台任务，导致每次 HTTP 响应刚发出，后台任务就因为 `context canceled` 悄无声息全失败！审查时一眼改成 `context.WithTimeout(context.WithoutCancel(r.Context()), ...)`。
> 3. **后台循环体里写了 `time.Sleep(...)` 却忘了监听 `<-ctx.Done()`**：导致服务滚动发布触发优雅停机时，Goroutine 迟迟不退出，最终被 Kubernetes 强行 `SIGKILL` 杀进程丢数据。

---

## 6. 动手实验（Hands-on）：Mini-Lab 3 全量验证

现在运行本任务配套的 **Mini-Lab 3（[lab03-concurrent-lru](./labs/lab03-concurrent-lru/README.md)）**，一次打通 `07` + `08` 全部核心实战：

- **实验目标**：
  1. 复现无锁 `BuggyLRU` 的 `-race` 数据竞态报警；
  2. 验证修复版并发安全泛型 `SafeLRU[K, V]` 在高并发读写、LRU 淘汰与 TTL 过期下 100% 通过 `-race`；
  3. 验证 `Context` 树形级联取消（父取消杀子、子取消不伤父与兄弟）、`WithCancelCause`、`WithoutCancel` 保留 `TraceID`、以及取消 `SafeLRU` 后台清理协程与多级并发任务后 **Goroutine 零泄漏**！
- **操作步骤（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab03-concurrent-lru

  # 1. 运行交互式控制台演示（亲眼看丢计数对比、LRU 淘汰、Context 树取消与 WithoutCancel）
  go run .

  # 2. 静态检查（含 copylocks 与 lostcancel 检查！）
  go vet ./...

  # 3. 全量自动化单元测试（强制开启 -race 竞态检测 + Goroutine 零泄漏门禁）
  go test -v -race ./...

  # 4. 可选抓虫演练：开启开关，亲眼观看 BuggyLRU 被 -race 现场抓获！
  $env:RUN_BUGGY_RACE="1"; go test -v -race -run TestBuggyLRU_ReproduceDataRace ./...
  Remove-Item Env:RUN_BUGGY_RACE
  ```
- **预期输出 / 验收标准**：
  - 步骤 2 `go vet ./...` 零警告；
  - 步骤 3 `go test -v -race ./...` 全部测试用例 100% PASS（含 `TestContext_TreeCancelAndNoGoroutineLeak` 与 `TestSafeLRU_JanitorCancelNoLeak`）；
  - 步骤 4 清晰打印 `WARNING: DATA RACE` 报警。

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障题**：线上某条 API 接口总超时设定为 3 秒（`ctxAPI`）。进入接口后，它先后调了两个子步骤：先派生一个 `ctxStep1, cancel1 := context.WithTimeout(ctxAPI, 2*time.Second)` 查数据库（实际耗时 1.8 秒），紧接着又派生 `ctxStep2, cancel2 := context.WithTimeout(ctxAPI, 2*time.Second)` 调下游 RPC。请问 `ctxStep2` 实际最多还能运行多久？如果 `ctxStep2` 超时了，`ctxStep2.Err()` 会返回什么？
2. **架构实战题（直通 Stage 4 AI 网关 `AetherGate`！）**：假设你在写一个 LLM 流式代理接口（SSE），用户发起提问后，Go 网关向上游 OpenAI/大模型 API 发起流式 HTTP 请求并边收 Token 边推给浏览器。如果大模型才吐出第 10 个字，浏览器用户突然点了“停止生成”按钮断开连接，请问 Go 的 `net/http` 和 `context.Context` 是如何帮你**毫秒级自动止损**、不再为剩下 2,000 个无用 Token 付钱的？
3. **代码审查题**：下面这段代码有什么隐藏问题？（提示：仔细看 `for` 循环里的 `defer`！）
   ```go
   func syncAllItems(parentCtx context.Context, ids []int) error {
       for _, id := range ids {
           ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
           defer cancel() // <-- 盯紧这一行！
           if err := syncOne(ctx, id); err != nil {
               return err
           }
       }
       return nil
   }
   ```

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（超时预算取紧规则）**：
   - `ctxStep2` 最多只能再运行 **1.2 秒**（而不是 2 秒）！因为父节点 `ctxAPI` 从启动算起总共只有 3 秒预算，步骤 1 已经用掉了 1.8 秒，剩余预算只有 1.2 秒。子 Context 的截止时间绝不能超过父 Context。
   - 1.2 秒后父节点 `ctxAPI` 到期级联触发取消，且到期原因是超时，因此 `ctxStep2.Err()` 返回 **`context.DeadlineExceeded`**。

2. **参考思路 2（SSE 断连即时止损链路）**：
   - 浏览器点击“停止生成” → 关闭 TCP 连接；
   - Go 服务端 `net/http` 底层检测到客户端连接断开，**立刻自动取消当前请求的 `r.Context()`**；
   - 你的网关在向上游大模型发请求时，用的是 `http.NewRequestWithContext(r.Context(), ...)`；
   - `r.Context()` 一取消，Go `http.Client` 立刻中止与上游大模型的 TCP 流连接并停止读取后续 SSE Chunk，上游推理服务感知断连后随即终止生成，从而实现全链路毫秒级止损省钱！

3. **参考思路 3（`for` 循环里写 `defer cancel()` 引发堆积泄漏）**：
   - **问题**：我们在 Stage 1A `00b` 学过，**`defer` 是在整个函数返回时才执行，而不是在每轮 `for` 循环结束时执行！** 如果 `ids` 有 10,000 个元素，这 10,000 个 `cancel` 函数和对应的子 Context + Timer 会全部堆积在内存里，直到整个 `syncAllItems` 全部跑完才一起释放！
   - **正确修复**：把循环体抽成独立子函数（如 `syncOneWithTimeout(parentCtx, id)`）让 `defer cancel()` 在每次调用结束就立刻执行；或者用匿名函数包裹单轮逻辑，或者在循环末尾显式调用 `cancel()`（注意所有 `return` 分支前都要调 `cancel()`）。

</details>

---

> **下一阶段预告**：恭喜你彻底攻克了 Go 最硬核的 **Stage 1B（并发编程核心）**！在接下来的 **Stage 1C（`M1-T4`）** 中，我们将进入测试、基准性能（Benchmark）、逃逸分析、三色 GC 与 `pprof`/`trace` 故障排查实战（`09-testing-benchmark-fuzzing.md`），学会用证据和数据把并发性能压榨到极致！
