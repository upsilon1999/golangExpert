# 06a — Channel 基础、阻塞死锁与 `select` 多路复用

> **所属阶段**：Stage 1B（并发编程核心）  
> **建议学习时长**：2.5 ~ 3 小时  
> **前置阅读**：[05 — 并发起步与 GMP 调度模型：打破单线程 Event Loop 心智](./05-goroutine-and-gmp-scheduler.md)  
> **下一篇**：[06b — 四大工程并发模式、背压思维与手写 Worker Pool](./06b-concurrency-patterns-and-worker-pool.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够熟练编写 **Channel（通道）**的全部基础操作（创建、发送、接收、`comma-ok` 判断关闭、`for range` 消费与单向通道约束）。
- [ ] 能够清晰分辨**无缓冲 Channel（同步握手）**与**有缓冲 Channel（有界队列）**的阻塞规则，完整背出并解释 Channel 在 `nil` / 正常 / 已关闭三种状态下的 9 种行为结果。
- [ ] 能够亲手复现并诊断经典的 `fatal error: all goroutines are asleep - deadlock!` 死锁错误，同时明白**“为什么线上服务的单协程卡死不会报 deadlock，而是变成致命的 Goroutine 泄漏”**。
- [ ] 能够熟练运用 **`select` 多路复用**实现多通道监听、非阻塞尝试、精准超时控制（`time.NewTimer`）以及利用 `nil` Channel 动态关闭监听分支。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：Go 并发世界有一句最著名的核心哲学——**“不要通过共享内存来通信，而要通过通信来共享内存（Do not communicate by sharing memory; instead, share memory by communicating）”**。如果说传统多线程是几个人拿着抢来的钥匙（锁）轮流翻同一个抽屉，那么 **Channel（通道）** 就是**工厂流水线上的传送带**：上游做好半成品往传送带上一放，下游从另一头拿走继续加工——同一份数据的“所有权”在同一时刻只属于一个人，天然避免了绝大多数并发打架！

| 并发通信维度 | TypeScript / JavaScript | Python | Go（Channel & `select` 心智） |
| :--- | :--- | :--- | :--- |
| **任务间传数据** | `Promise` 返回值 / `EventEmitter` / Worker `postMessage` | `queue.Queue`（线程）或 `asyncio.Queue`（协程） | **一等公民 `chan T`**：强类型、原生并发安全、自带阻塞与唤醒协调能力 |
| **多路竞态等待** | `Promise.race([p1, p2])` | `asyncio.wait(..., FIRST_COMPLETED)` | **`select` 语句**：同时监听多个 Channel 的可读/可写事件，哪个先就绪就执行哪个 |
| **超时控制** | `Promise.race([task, sleep(1000)])` / `AbortSignal.timeout` | `asyncio.wait_for(coro, timeout=1.0)` | **`select` + `time.NewTimer` / `time.After`**（下一阶段的 `context.WithTimeout` 底层也是 Channel） |
| **结束通知** | 回调结束或 `AbortController.abort()` | 放哨兵值（如 `None`）或关闭队列 | **`close(ch)` 广播机制**：关闭后，所有正在等待该 Channel 的接收方都会**同时瞬间收到通知**！ |

---

## 3. 核心原理深度剖析

### 3.0 先会用再深挖：Channel 日常 6 大基础语法速查

在 Go 中，通道的类型写作 `chan T`（只能传输 `T` 类型的数据），箭头 `<-` 的方向永远直观地表示**数据的流向**：

```go
// 1. 创建通道（必须用 make 初始化！只写 var ch chan int 得到的是 nil 通道）
unbuffered := make(chan string)    // 无缓冲通道（容量为 0）
buffered := make(chan string, 10)  // 有缓冲通道（最多暂存 10 条消息）

// 2. 发送数据到通道（箭头指向 ch：把值推进管道）
buffered <- "hello"

// 3. 从通道接收数据（箭头离开 ch：把值从管道取出来）
msg := <-buffered                  // 取出 "hello"

// 4. 带状态接收（comma-ok 惯用法）：区分“读到正常零值”还是“通道已被关闭”
val, ok := <-buffered              // ok == true 表示读到有效数据；ok == false 表示通道已关闭且已读空

// 5. 关闭通道（只能由发送方调用，通知下游“不会再有新数据了”）
close(buffered)

// 6. 自动循环消费，直到通道被关闭且里面残留的数据全部读完后自动退出循环
for item := range unbuffered {
    _ = item
}
```

> **提示**：你还可以用 `len(ch)` 查看缓冲通道里**当前排队的元素个数**，`cap(ch)` 查看**缓冲区总容量**。但在并发场景下，`len(ch)` 读完的下一纳秒就可能被别的协程改掉，所以它只能用来打监控指标，**切勿拿 `if len(ch) > 0` 当并发判断条件**！

---

### 3.1 无缓冲 vs 有缓冲：接力棒 vs 丰巢快递柜

这是初学者最容易卡壳的地方：**Channel 不仅用来传数据，它还自带“阻塞同步（Synchronization）”能力**。

#### 1. 无缓冲 Channel（`make(chan T)`，容量 = 0）—— “接力赛面对面交接棒”
- **核心规则**：发送方执行 `ch <- x` 时，**如果此刻没有另一个 Goroutine 正在执行 `<-ch` 准备接棒，发送方就会原地挂起（阻塞）**，直到接收方赶来把数据亲手接走！反之，接收方先到也会原地等发送方。
- **底层语义**：发送和接收必须在时间上**“面对面握手完成（Rendezvous）”**。它表达的是**强同步**：“我知道我发出的数据，此刻一定已经被对方拿到了。”

```mermaid
sequenceDiagram
    participant Sender as 发送方 Goroutine A
    participant Unbuf as 无缓冲通道 make(chan int)
    participant Receiver as 接收方 Goroutine B

    Sender->>Unbuf: ch <- 42（此时没人接，A 原地阻塞挂起！）
    Note over Sender: G-A 暂停（不占 CPU 线程）
    Receiver->>Unbuf: v := <-ch（B 赶到现场准备接棒）
    Unbuf-->>Receiver: 直接拷贝 42 给 B
    Unbuf-->>Sender: 握手完成！唤醒 A 继续往下执行
```

#### 2. 有缓冲 Channel（`make(chan T, 3)`，容量 = 3）—— “只有 3 个格子的丰巢快递柜”
- **底层结构**：Go 运行时在堆上维护一个定长的**环形队列（Ring Buffer）** + 一把内部互斥锁 + 两个等待队列（阻塞的发送者队列 / 阻塞的接收者队列）。
- **核心规则**：
  - **队列未满时**（已存 `0, 1, 2` 个）：快递员（发送方）把包裹放进空格子后**立刻转身离开（不阻塞）**，哪怕收件人还没来！
  - **队列已满时**（3 个格子全满了）：第 4 个包裹放不进去，发送方**被迫原地阻塞等待**，直到收件人取走至少 1 个包裹腾出空格子。
  - **队列为空时**（0 个包裹）：收件人（接收方）来取件发现空空如也，**被迫原地阻塞等待**，直到快递员放进新包裹。
- **底层语义**：它提供了一定程度的**异步解耦**与**流量缓冲**；而当容量写满时阻塞发送方，天然形成下一篇要讲的**背压（Backpressure）**机制！

```mermaid
flowchart LR
    P["生产者发送 ch <- x<br/>（格子满时阻塞！）"] --> Q
    subgraph Q["有缓冲 Channel（容量=3 的环形队列）"]
        direction LR
        S0["格 0: 任务 A"] --> S1["格 1: 任务 B"] --> S2["格 2: 空"]
    end
    Q --> C["消费者接收 <-ch<br/>（格子空时阻塞！）"]
```

---

### 3.2 必背：Channel 全状态操作真理表（面试 & 排障保命表）

几乎所有线上关于 Channel 的 `panic` 或永久卡死，都逃不出下面这张 **3 × 3 真理表**：

| 通道当前状态 | 发送 `ch <- v` | 接收 `v, ok := <-ch` | 关闭 `close(ch)` |
| :--- | :--- | :--- | :--- |
| **`nil` 通道**（未 `make` 或显式置 `nil`） | **永久阻塞** | **永久阻塞** | **触发 `panic`** |
| **正常打开（Open）** | 未满则写入；满了则阻塞 | 有数据则读出（`ok=true`）；空则阻塞 | **正常关闭**（广播唤醒所有阻塞中的接收者） |
| **已关闭（Closed）** | **触发 `panic`**（`send on closed channel`） | **绝不阻塞！** 若缓冲还有残留数据先按序读完（`ok=true`）；读空后立刻返回**类型零值且 `ok=false`** | **触发 `panic`**（`close of closed channel`） |

**请重点记住这 3 条推论（极其有用！）**：
1. **关闭通道不会清空缓冲里还没读完的数据**：就像超市宣布“不再进新客人”，但已经在收银台排队的客人依然会被正常结账送走，直到队伍清空后，下一次读取才会得到 `(零值, false)`。
2. **`close(ch)` 是 Go 里唯一的一对多广播原语**：如果 100 个 Worker 都在监听 `<-stopCh`，主协程只要执行一次 `close(stopCh)`，这 100 个 Worker 会在同一微秒内全部解除阻塞！因为“读已关闭通道永远不阻塞且返回零值”。
   - **为什么信号通道都用 `chan struct{}` 而不是 `chan bool`？** 在第 `01` 篇内存模型中我们学过，空结构体 `struct{}` 占用 **0 字节内存**！用 `done := make(chan struct{})` 既向读代码的人明确表达“这个通道**只传事件信号、不传业务数据**”，又做到真正的零内存传输开销（若要发送单个信号可写 `done <- struct{}{}`；若要广播给全体退出则直接 `close(done)`）。
3. **向 `nil` 通道读写会永久阻塞**：听起来像个坑，但在后面的 `select` 里却是一项**神级技巧**（可以用来动态禁用某个 `case` 分支）。

---

### 3.3 经典死锁（Deadlock）复现与“线上隐形泄漏”真相

每个 Go 初学者在第一周几乎都一定会亲眼撞见这行红色报错：
```text
fatal error: all goroutines are asleep - deadlock!
```

来看一段最短的复现代码：
```go
package main

import "fmt"

func main() {
	ch := make(chan int) // 无缓冲通道
	ch <- 42             // ❌ 卡死！主协程在等有人来接 42，但程序里只有主协程这 1 个人！
	fmt.Println(<-ch)    // 这一行永远执行不到
}
```
**为什么会死锁？**
- `main` 所在的 Goroutine 执行到 `ch <- 42` 时，由于通道无缓冲且此刻没有任何其他 Goroutine 正在执行 `<-ch`，于是 `main` 把自己挂起等待；
- Go 运行时调度器环顾四周，发现**整个进程里所有的 Goroutine 全部处于休眠等待状态**，再也不可能有外力来唤醒它们了，于是立刻终止程序并抛出 `all goroutines are asleep - deadlock!`。

**修复方法有两种**：
1. **最常用**：让发送或接收发生在**另一个 Goroutine** 中（`go func() { ch <- 42 }()`，主协程执行 `<-ch`）；
2. **仅当容量确定有界时**：改为有缓冲通道 `make(chan int, 1)`，这样发送完 `42` 不会阻塞，主协程可以接着往下执行 `<-ch`。

> **架构师冷酷真相（极其重要！）**：  
> 千万不要以为“Go 运行时自带死锁检测，所以线上如果写错了阻塞就会自动报错提醒我”！  
> Go 的死锁检测器**只有在“整个进程 100% 所有 Goroutine 全都睡死了”的极端情况下才会触发**。在真实的 Web 后端服务里，主协程的 HTTP Server 监听循环永远在醒着等待新请求！所以哪怕你某个请求里启动的子 Goroutine 永远卡死在 `ch <- result` 上，Go **根本不会报 deadlock**——这些卡死的 Goroutine 会像僵尸一样一条条永久留在内存里，几小时后直接把 32GB 内存吃光触发 OOM！这就是大名鼎鼎的 **Goroutine 泄漏（Goroutine Leak）**。

---

### 3.4 关闭原则与单向通道（把规矩写进编译器）

既然“向已关闭的 Channel 发送数据”和“重复关闭 Channel”都会直接 `panic`，那团队多人协作时怎么保证绝不出错？牢记 Go 社区铁律：

> **Channel 关闭黄金法则：“谁写谁关（Sender closes, never receiver）”**
> - **单个发送方 → 单个或多个接收方**：由该唯一发送方在全部发完后 `close(ch)`，接收方只管 `for v := range ch` 读取。
> - **多个发送方 → 接收方**：**任何单个发送方都不能直接 `close(ch)`**（否则另一个发送方再写就 panic）！正确做法是增加一个协调者协程，用 `sync.WaitGroup` 等所有发送方全部完工后，再由协调者统一 `close(ch)`（我们在 `06b` 的 Fan-in 模式中立刻实战）。
> - **不关通道会内存泄漏吗？** **不会！** Channel 只是普通内存对象，只要没有任何 Goroutine 再引用它，Go 的垃圾回收器（GC）就会自动回收它。只有当下游需要通过 `for range` 感知“数据流已结束”时，才需要主动 `close`。

为了防止接手你代码的同事（或 AI）手滑在消费者函数里调了 `close(ch)`，Go 提供了**单向通道（Directional Channel）**类型约束：

```go
// chan<- int：只写通道（Send-only），函数内部只能向里面发数据或 close，尝试读取直接编译报错！
func producer(out chan<- int) {
	defer close(out)
	for i := 1; i <= 3; i++ {
		out <- i
	}
}

// <-chan int：只读通道（Receive-only），函数内部只能读数据，尝试发送或 close(in) 直接编译报错！
func consumer(in <-chan int) {
	for v := range in {
		fmt.Println("收到:", v)
	}
}
```
> **小贴士**：双向通道 `chan int` 可以**隐式自动转换**为单向通道 `chan<- int` 或 `<-chan int` 传给函数，但反之不能把单向转回双向。**好习惯：所有接收 Channel 参数的函数签名，只要只读就写 `<-chan T`，只要只写就写 `chan<- T`！**

---

### 3.5 `select` 多路复用深度剖析

如果你需要同时等待**多个 Channel**（比如：“等数据库查询结果回来，**或者** 500 毫秒超时了就放弃，**或者**用户取消了请求”），单个 `<-ch` 阻塞会卡死在某一路上。这时就需要 Go 并发的另一把瑞士军刀——**`select`**。

#### 1. `select` 的 4 条核心规则
```go
select {
case res := <-resultCh:
    fmt.Println("拿到结果:", res)
case err := <-errCh:
    fmt.Println("收到错误:", err)
case outCh <- data:
    fmt.Println("成功发送给下游")
case <-timer.C:
    fmt.Println("等待超时！")
}
```
- **规则 1（全部未就绪）**：如果所有 `case` 的通道此刻都不可读/不可写，且没有 `default` 分支，当前 Goroutine 会阻塞挂起，直到**任意一个** `case` 就绪被唤醒。
- **规则 2（多个同时就绪）**：如果同一时刻有 2 个以上的 `case` 都就绪了，Go 运行时会**伪随机公平挑选其中一个执行**——千万不要以为写在最上面的 `case` 优先级更高！（这种设计是为了防止高流量的第一个分支把后面的分支永久“饿死”）。
- **规则 3（带 `default` 分支）**：只要写了 `default`，`select` 就变成了**绝对非阻塞**——如果所有通道此刻都没就绪，立刻执行 `default` 返回。适合做“尝试入队，满了立刻丢弃/降级报错”。
- **规则 4（`nil` 通道分支自动隐身）**：由于向 `nil` 通道读写会永久阻塞，在 `select` 里把某个分支的通道变量设为 `nil`，相当于**动态关闭了这个 `case` 分支**，它永远不会被选中！

```mermaid
flowchart TD
    Start["进入 select 语句"] --> Check{"扫描所有 case 的通道<br/>是否有任意分支已就绪？"}
    Check -- "有 1 个就绪" --> ExecOne["直接执行该 case"]
    Check -- "有多个同时就绪" --> Rand["伪随机公平挑选 1 个执行<br/>（防止上方分支饿死下方分支）"]
    Check -- "全部未就绪" --> HasDef{"是否写了 default 分支？"}
    HasDef -- "有 default" --> ExecDef["立刻执行 default（非阻塞）"]
    HasDef -- "无 default" --> Block["挂起当前 G，同时注册到所有非 nil 通道的等待队列<br/>任意一个就绪立刻唤醒并取消其余注册"]
```

#### 2. 实战精髓：优雅超时控制、周期心跳（`Ticker`）与 `nil` Channel 动态禁用分支

先看超时控制的推荐写法（一次性定时器 `time.NewTimer`）：
```go
func waitWithTimeout(resCh <-chan string, timeout time.Duration) (string, error) {
	// 推荐使用 time.NewTimer + defer timer.Stop()，而不是直接在高频循环中调用 time.After
	timer := time.NewTimer(timeout)
	defer timer.Stop() // 如果 resCh 提前返回，立刻释放底层定时器资源

	select {
	case res := <-resCh:
		return res, nil
	case <-timer.C:
		return "", fmt.Errorf("operation timed out after %v", timeout)
	}
}
```

如果你的场景不是“一次性超时”，而是**“每隔固定时间做一件事”**（比如健康巡检、心跳上报，类比 JS 的 `setInterval`），请使用 **`time.NewTicker`**，并且务必搭配 `defer ticker.Stop()` 防止定时器泄漏：
```go
func runHeartbeat(done <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop() // 退出循环时必须 Stop，否则后台定时器会持续滴答占用资源

	for {
		select {
		case <-done:
			fmt.Println("收到停止信号，心跳结束")
			return
		case now := <-ticker.C:
			fmt.Println("发送心跳:", now.Format("15:04:05"))
		}
	}
}
```

再看一个让无数老手拍案叫绝的技巧——**用 `nil` Channel 同时读完两个独立关闭的通道**：
假设上游有两个通道 `chA` 和 `chB`，都会陆续发数据并各自 `close`。如果某个通道关闭后你不把它置为 `nil`，`for { select { case v, ok := <-chA: ... } }` 会因为“读已关闭通道永远不阻塞”而无限疯狂命中这个 `case`，把 CPU 烧到 100%！
```go
// 当 chA 关闭时，把它赋值为 nil：下一轮 select 会彻底忽略 chA！
for chA != nil || chB != nil {
	select {
	case v, ok := <-chA:
		if !ok {
			chA = nil // 关键：动态禁用本分支，绝不空转！
			continue
		}
		fmt.Println("来自 A:", v)
	case v, ok := <-chB:
		if !ok {
			chB = nil // 关键：动态禁用本分支
			continue
		}
		fmt.Println("来自 B:", v)
	}
}
```

---

### 3.6 完整可运行代码剖析

本篇全部机制均已完整落地在 [lab02-worker-pool/channel_demo.go](./labs/lab02-worker-pool/channel_demo.go)，函数与本篇知识点一一对应：
- `DemoUnbufferedHandshake`：验证无缓冲通道面对面交接棒时序（对应 3.1）；
- `DemoBufferedQueue`：验证有缓冲队列写入、关闭后按序排空与读空返回 `(0, false)`（对应 3.1 & 3.2）；
- `WaitWithTimeout` / `TryEnqueue`：验证 `select` + `time.NewTimer` 超时与 `select + default` 非阻塞快速失败（对应 3.5）；
- `MergeTwoChannelsUntilClosed`：验证关闭后置 `nil` 动态禁用 `select` 分支（对应 3.5）；
- `TriggerClassicDeadlock`：供你按需开关亲眼复现单协程无缓冲死锁现场（对应 3.3）。

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool

# 1. 正常运行全部 Channel 与 select 演示
go run .

# 2. 运行针对 Channel 与 select 的专项单元测试（开启竞态检测）
go test -v -race -run TestChannel ./...
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：接收方关闭通道，导致发送方直接 `panic` 崩溃
- **❌ 错误写法**：
  ```go
  // 接收方收到 1 条数据就顺手 close(ch)，发送方下一行 ch <- 2 直接 panic！
  go func() {
      ch <- 1
      ch <- 2 // 💥 panic: send on closed channel
  }()
  v := <-ch
  close(ch) // 绝不允许接收方关闭通道！
  ```
- **✅ 正确写法**：
  - 永远遵循“谁写谁关”。如果接收方想告诉发送方“我不要更多数据了，请停下来”，应该**另建一个只读退出信号通道 `done := make(chan struct{})`**，由接收方 `close(done)` 通知发送方，发送方收到 `<-done` 后自行停止发送并关闭数据通道 `ch`！

### 坑 2：在无限循环 `for { select { ... default: } }` 里写 `default` 烧干 CPU
- **❌ 错误写法（忙等待 Busy Loop，单核 CPU 瞬间飙到 100%）**：
  ```go
  for {
      select {
      case msg := <-ch:
          handle(msg)
      default:
          // 没有消息时什么也不干，一秒钟空转几千万次，把整个 CPU 核心直接烧红！
      }
  }
  ```
- **✅ 正确写法**：
  - 如果你就是想等消息，**直接删掉 `default`**，让 `select` 阻塞挂起（0% CPU 占用），有消息时运行时自动微秒级唤醒；
  - `default` 只适合用在**单次非阻塞尝试**（如 `select { case ch <- x: return true; default: return false }`）中。

### 坑 3：不检查 `ok`，把“通道已关闭产生的零值”误当成真实业务数据
- **❌ 错误写法**：
  ```go
  // 当 priceCh 被关闭后，<-priceCh 会无限返回 0！
  // 如果你用来更新商品价格，所有商品会被刷成 0 元免费送！
  price := <-priceCh
  updatePrice(itemID, price)
  ```
- **✅ 正确写法**：
  ```go
  price, ok := <-priceCh
  if !ok {
      return // 通道已关闭且无剩余数据，安全退出
  }
  updatePrice(itemID, price)
  ```

### 坑 4：在高频循环里滥用 `time.After`
- **❌ 隐蔽性能/内存坑**：
  ```go
  for {
      select {
      case job := <-jobs:
          process(job)
      case <-time.After(1 * time.Minute): // ⚠️ 每处理 1 个 job 都会新建一个 1 分钟后才过期的 Timer！
          log.Println("idle timeout")
      }
  }
  ```
  - **原理解析**：如果每秒处理 10 万个 `job`，就会在 1 分钟内创建 **600 万个定时器**。在 Go 1.22 及之前版本中，未到期的 `time.After` 无法被 GC 回收，会引发灾难性内存泄漏！虽然 **Go 1.23+** 已经优化了运行时让未引用的 `Timer` 可以被 GC 回收，但在高频热路径里每轮都 `new` 一个 `Timer` 依然会带来海量堆分配和 GC 压力。
- **✅ 生产级正确写法（复用单个 `time.NewTimer`）**：
  ```go
  timer := time.NewTimer(1 * time.Minute)
  defer timer.Stop()

  for {
      select {
      case job, ok := <-jobs:
          if !ok {
              return
          }
          process(job)
          // Go 1.23+ 可以直接安全调用 Reset（老版本需先 Stop 并排空 timer.C）
          timer.Reset(1 * time.Minute)
      case <-timer.C:
          log.Println("idle timeout")
          return
      }
  }
  ```

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：是不是所有并发都应该用 Channel？（预告第 `07` 篇）

很多初学者刚学完 Go 名言“用通信共享内存”，就走上极端——连给一个普通计数器 `count++` 都要起一个专门的 Goroutine + Channel，结果代码又绕又慢！请先记住这条清晰的架构边界：

| 并发需求 | 推荐方案 | 原因 |
| :--- | :--- | :--- |
| **任务分发、流水线传递、数据所有权转移、异步结果通知、超时/取消信号** | ✅ **Channel + `select`** | 语义天然表达“协作与流转”，不易写错顺序 |
| **保护共享内存状态**（如内存缓存 Map、全局计数器、对象内部字段读写） | ✅ **`sync.Mutex` / `sync/atomic`**（见第 `07` 篇） | 简单直接、性能远高于 Channel，无需额外常驻 Goroutine |

### 5.2 AI 生成代码审查哨兵
> 当 AI 帮你写带 Channel 和 `select` 的 Go 代码时，请务必像鹰一样盯住以下 **3 处高危隐患**：
> 1. **向无缓冲 Channel 发送结果但调用方可能已超时退出**：AI 写超时控制时经常写成 `go func() { resCh <- slowCall() }()` 搭配 `select { case <-resCh: ... case <-timer.C: return }`。**致命缺陷**：一旦超时返回，没人再读 `resCh`，子协程永远卡死在 `resCh <- ...` 上造成 **Goroutine 永久泄漏**！修复很简单：把 `resCh` 改为容量为 1 的缓冲通道 `make(chan Result, 1)`，或者在发送端也用 `select` 监听取消信号。
> 2. **忘记关闭通道导致下游 `for range` 永久挂死**：检查每一个被 `for range` 消费的 Channel，追踪它的唯一发送方是否用 `defer close(ch)` 确保了所有退出路径都会关闭。
> 3. **多发送方竞相 `close(ch)`**：如果启动了 N 个 Worker 往同一个 `results` 通道写数据，千万不能在每个 Worker 里写 `defer close(results)`！必须另起一个收集协调协程 `wg.Wait()` 后只关一次。

---

## 6. 动手实验（Hands-on）

- **实验目标**：
  1. 跑通 [lab02-worker-pool](./labs/lab02-worker-pool/README.md) 中的 Channel 基础与 `select` 超时、双通道 `nil` 动态禁用演示；
  2. **亲手触发并观察经典的 `fatal error: all goroutines are asleep - deadlock!`**，把阻塞机制刻进肌肉记忆。
- **操作步骤（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool

  # 步骤 1：正常跑通所有 Channel 演示与竞态单元测试
  go test -v -race -run TestChannel ./...

  # 步骤 2：开启死锁体验开关，亲眼观察 Go 运行时死锁报错与调用栈！
  $env:DEMO_DEADLOCK="1"; go run .

  # 步骤 3：观察完毕后清理临时环境变量
  Remove-Item Env:DEMO_DEADLOCK
  ```
- **预期输出 / 验收标准**：
  - 步骤 1 中 `TestChannel` 系列测试全部 PASS（含超时无泄漏、双通道 `nil` 禁用关闭、`select` 非阻塞行为校验）；
  - 步骤 2 中终端会明确打印 `fatal error: all goroutines are asleep - deadlock!` 并精确定位到无缓冲通道发送的那一行代码。

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障题**：看下面这段带超时的查询代码，当 `slowDBQuery()` 耗时 2 秒、超时阈值是 500ms 时，接口成功返回了超时错误。但如果线上每秒有 1000 个这样的超时请求，10 分钟后服务会出什么严重事故？仅改**1 个字符**就能避免本次泄漏，应该改哪里？
   ```go
   func queryWithTimeout() (string, error) {
       ch := make(chan string) // <-- 盯紧这一行
       go func() {
           ch <- slowDBQuery()
       }()
       timer := time.NewTimer(500 * time.Millisecond)
       defer timer.Stop()
       select {
       case v := <-ch:
           return v, nil
       case <-timer.C:
           return "", errors.New("timeout")
       }
   }
   ```
2. **原理题**：如果一个缓冲容量为 3 的 Channel 里目前存着 `[10, 20]` 两个元素，此时发送方调用了 `close(ch)`。接下来接收方连续执行 3 次 `v, ok := <-ch`，每次得到的 `v` 和 `ok` 分别是什么？
3. **设计题**：在 `select` 中，假设同时有 `case <-ctxDone:`（取消信号）和 `case job := <-jobCh:`（任务到达），当两者**同时就绪**时，Go 会一定优先执行取消分支吗？如果业务要求“一旦取消就绝对不再处理新任务”，该怎么写？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（超时背后的 Goroutine 泄漏）**：
   - **事故**：`ch` 是无缓冲通道。500ms 超时后 `queryWithTimeout` 直接返回，再也没人读取 `ch`；1.5 秒后 `slowDBQuery()` 返回结果执行 `ch <- ...` 时会**永久阻塞**！每秒泄漏 1000 个 Goroutine + 对应请求栈与对象，10 分钟就是 60 万个僵尸协程，很快 OOM。
   - **一行修复**：将 `make(chan string)` 改为 `make(chan string, 1)`！这样即使主协程已经超时离开，子协程也能把结果放进这 1 个缓冲格子里并顺利结束退出，随后整个无人引用的 `ch` 会被 GC 正常回收。（更彻底的架构解法则是把 `context.Context` 传进 `slowDBQuery(ctx)` 从源头取消查询，详见第 `08` 篇）。

2. **参考思路 2（关闭后读取残留缓冲）**：
   - 第 1 次：`v = 10, ok = true`（先把缓冲里排队的旧数据读完）
   - 第 2 次：`v = 20, ok = true`
   - 第 3 次：`v = 0, ok = false`（通道已关闭且已读空，立刻返回 `int` 零值与 `false`，绝不阻塞）

3. **参考思路 3（`select` 随机性与严格优先取消）**：
   - **不会！** `select` 在多个 `case` 同时就绪时是**伪随机 50%/50% 选择**的，所以仍有 50% 概率再多处理一个 `job` 才退出。
   - **严格优先写法（双重检查 / Double-Check 模式）**：在进入主 `select` 之前，先加一个带 `default` 的非阻塞 `select` 优先检查取消信号：
     ```go
     select {
     case <-done:
         return // 只要已取消，100% 优先退出！
     default:
     }
     select {
     case <-done:
         return
     case job := <-jobCh:
         handle(job)
     }
     ```

</details>

---

> **下一篇**：掌握了 Channel 和 `select` 这两块积木后，我们终于可以把它们拼装成生产后端最常用的工业级架构组件了！欢迎进入 [06b — 四大工程并发模式、背压思维与手写 Worker Pool](./06b-concurrency-patterns-and-worker-pool.md)。
