# 05 — 并发起步与 GMP 调度模型：打破单线程 Event Loop 心智

> **所属阶段**：Stage 1B（并发编程核心）  
> **建议学习时长**：2.5 ~ 3 小时  
> **前置阅读**：[04 — 错误处理哲学：`error` 链、`Is`/`As` 与 `panic`/`recover` 红线](./04-error-handling-philosophy.md)  
> **下一篇**：[06a — Channel 基础、阻塞死锁与 `select` 多路复用](./06a-channel-basics-and-select.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够用直白语言讲清**进程（Process）**、**线程（Thread）**与**协程（Coroutine / Goroutine）**的本质差异，并准确区分**并发（Concurrency）**与**并行（Parallelism）**。
- [ ] 能够徒手画出 Go 的 **GMP 调度模型（G / M / P）**流转图，解释清楚 **Work Stealing（工作窃取）**、**系统调用（Syscall）阻塞解绑**、**网络轮询器（Netpoller）**与**2KB 栈动态扩缩容**如何共同支撑“单机轻松跑 10 万个 Goroutine”。
- [ ] 能够把 **Go GMP 多核调度** 与 **JavaScript 单线程 Event Loop**、**Python GIL / `asyncio`** 做出清晰对比，彻底明白“为什么 Go 代码可以放心地写看似‘同步阻塞’的风格，却依然拥有极高并发吞吐”。
- [ ] 能够正确使用 `go` 关键字启动并发任务，避开**主协程提前退出丢任务**、**子 Goroutine 未捕获 `panic` 直接拖垮全进程**与**无上限创建 Goroutine**三大初学者高发事故。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在 JS（Node.js/浏览器）里，整个店里只有 **1 个超级手快的厨师（主线程 Event Loop）**，靠把耗时任务（炖汤/网络 IO）丢给后台锅具并盯紧回调队列来显得“同时做很多事”——但只要有人让他切 10 万斤土豆（CPU 密集计算），整家店就卡死了；而在 Go 里，系统自动按你的 CPU 核心数雇了 **N 个全能厨师（M/P）**，把成千上万张菜谱订单（Goroutine）智能分发到每个厨师手边，既能并发处理 IO，又能真正多核并行切土豆，而且你写菜谱时完全不需要写 `async/await`！

| 并发维度 | TypeScript / JavaScript（V8 / Node.js） | Python（CPython / `asyncio`） | Go（Goroutine + GMP 运行时） |
| :--- | :--- | :--- | :--- |
| **执行模型** | **单线程 Event Loop**（微任务队列 + 宏任务队列） | 多线程受 **GIL（全局解释器锁）** 限制无法多核并行 CPU；`asyncio` 为单线程事件循环 | **M:N 多核并发调度**：百万级用户态 Goroutine 映射到少量 OS 线程，充分利用所有 CPU 核心 |
| **函数染色问题** | 严重：一旦调用 `async` 函数，整条调用链都要传染 `async/await` | 严重：`async def` 和普通 `def` 彻底割裂，生态分成同步库和异步库两套 | **无函数染色（Colorless）**：所有代码都写同步直觉风格，加一个 `go` 关键字即可异步并发 |
| **CPU 密集计算** | 阻塞主线程，整个页面/服务卡死（需靠 `Worker Threads` 绕路） | 多线程因 GIL 依然串行（需靠 `multiprocessing` 起多进程） | 原生多核并行，且 Go 运行时支持**异步抢占调度**，不会因单个死循环饿死其他任务 |
| **并发体开销** | 每个 `Promise` 轻量，但无真正多核共享执行上下文 | OS 线程栈约 1~8MB；`multiprocessing` 进程开销更大 | 每个 Goroutine 初始栈仅 **2 KB**，可按需自动扩缩容，单机 32GB 轻松承载数十万 Goroutine |
| **异常/崩溃传播** | 未捕获的 `Promise rejection` 可由全局监听器拦截 | 线程内未捕获异常通常只终止该子线程，不一定会杀死主进程 | **极其严格**：任意子 Goroutine 内未 `recover()` 的 `panic`，都会**立刻导致整个 Go 进程崩溃退出**！ |

---

## 3. 核心原理深度剖析

### 3.1 零基础扫盲：进程、线程、协程与“并发 vs 并行”

如果你过去 3 年主要写前端或 Python 脚本，很可能听过“进程、线程、协程、并发、并行、内核态切换”，但从未把它们在脑中串成一张清晰的画面。我们先用**“大型中央厨房”**来一次性讲透：

1. **进程（Process）= 一整家独立餐厅（资源分配的最小单位）**
   - 当你在电脑上打开 Chrome、VS Code 和一个编译好的 Go 程序，操作系统（OS）会为每个程序分配一套**彼此隔离的独立内存空间**、打开的文件句柄和环境变量。
   - 餐厅之间互相隔离（Chrome 崩了不会导致 VS Code 一起崩），但开一家新餐厅（创建进程）代价最贵、餐厅之间传东西（进程间通信 IPC）也最慢。
2. **线程（Thread / OS Thread）= 餐厅里的正式厨师（CPU 调度的最小单位）**
   - 一家餐厅里可以雇多个厨师，他们**共享同一家餐厅的冰箱和案板（共享进程内存）**，各自同时炒不同的菜。
   - 线程由**操作系统内核（OS Kernel）**直接管理和调度。缺点是雇一个正式厨师代价不低：
     - **内存贵**：Linux/Windows 上一个 OS 线程默认要预先划走 **1 MB ~ 8 MB** 的固定栈内存。如果你想同时服务 10 万个网络长连接，按“一连接一线程”算，光栈内存就要吃掉 100 GB 以上，32 GB 的机器直接内存溢出（OOM）。
     - **切换贵（内核态上下文切换 Context Switch）**：操作系统暂停线程 A、换上线程 B 时，CPU 必须从**用户态（User Space，普通程序运行模式）**陷入**内核态（Kernel Space，操作系统特权模式）**，保存几十个硬件寄存器、刷新 CPU 缓存，一次切换耗时在 **1 ~ 2 微秒** 级别。线程数量上万后，CPU 光忙着“换人”就累死了，干不了正事。
3. **协程（Coroutine）与 Goroutine = 餐厅里的“超轻量订单工单”（用户态调度单位）**
   - 既然操作系统线程太重、太贵，那能不能只雇少量正式厨师（比如和 8 核 CPU 对应的 8~16 个 OS 线程），然后把 10 万个任务拆成 10 万张极轻量的“任务工单”，由**编程语言自己的调度器（在用户态内部）**安排厨师轮流处理？
   - 这就是**协程**的核心思想，Go 把自己内置的、支持多核调度的协程命名为 **Goroutine**。
   - 一个 Goroutine 刚出生时只占 **2 KB** 内存（是 OS 线程的 1/500 ~ 1/4000！）；并且切换两个 Goroutine 不需要惊动操作系统内核，只需在用户态保存极少数关键寄存器，耗时约 **0.1 ~ 0.2 微秒**（比 OS 线程切换快近一个数量级）。

#### 顺手彻底分清：并发（Concurrency）vs 并行（Parallelism）

Go 语言之父之一 Rob Pike 有一句经典名言：
> **Concurrency is about dealing with lots of things at once. Parallelism is about doing lots of things at once.**  
> （并发是“同时应对多件事的结构设计”，并行是“同一物理时刻同时执行多件事的硬件能力”。）

- **并发（Concurrency）**：哪怕只有 **1 个 CPU 核心**（1 个厨师），厨师把汤放上灶台烧着（等待 IO），转身去切菜，切两下再看一眼汤，让多件事交替推进，这就是并发。JS 的 Event Loop 就是**单核并发**。
- **并行（Parallelism）**：你有 **8 个 CPU 核心**（8 个厨师），在同一纳秒里，厨师 1 在切菜、厨师 2 在炒肉、厨师 3 在摆盘，物理上同时推进，这就是并行。
- **Go 的威力**：你用 Goroutine 写出清晰的**并发结构**，Go 运行时（Runtime）会自动根据机器 CPU 核数把它无缝变成**多核并行执行**。

---

### 3.2 为什么 JS 单线程 Event Loop 撑不住 CPU 密集任务，而 Go 可以？

先回忆一下你在 Node.js 或浏览器里熟悉的 **Event Loop** 工作方式：

```mermaid
flowchart LR
    subgraph JS["JavaScript / Node.js（单线程 Event Loop）"]
        CallStack["唯一主线程 Call Stack<br/>执行 JS 代码"]
        Micro["微任务队列<br/>Promise.then"]
        Macro["宏任务队列<br/>setTimeout / IO 回调"]
        Libuv["底层异步 IO 池<br/>epoll / libuv"]
        CallStack -->|"发起 fetch / 读文件"| Libuv
        Libuv -->|"IO 就绪推入回调"| Macro
        CallStack -->|"栈清空后优先清空"| Micro
        Micro -->|"清空后取一个"| Macro
        Macro --> CallStack
    end
```

在 JS 模型下有两个结构性局限：
1. **只要 Call Stack 里有一段耗时 500ms 的同步代码**（比如大 JSON 解析、加密哈希、复杂风控计算），微任务和宏任务队列全部堵死，后续所有 HTTP 请求全部延迟飙升。
2. **代码被“异步语法”割裂**：你必须不停用 `async/await` 告诉引擎“我这里要交出控制权了”，无法像写普通同步代码一样自然地等待 IO。

那么 Go 是如何做到**既像写同步代码一样简单，又不会卡死线程，还能跑满多核 CPU**的？答案就是 Go 运行时的心脏——**GMP 调度模型**。

---

### 3.3 Go 的心脏：GMP 调度模型深度图解

在 Go 运行时里，有三个核心字母，记住它们的角色与厨房类比，你就掌握了 Go 并发的 80% 底层秘密：

- **G（Goroutine）= 任务工单**：代表你用 `go fn()` 启动的一个协程。里面记录着该任务当前执行到哪一行代码（指令指针）、自己的 2KB 初始栈空间、状态（运行中 / 可运行 / 阻塞等待）。
- **M（Machine）= 操作系统真实线程（OS Thread）= 真正干活的厨师**：CPU 实际执行的实体。没有 M，代码就没法在 CPU 上跑起来。
- **P（Processor）= 逻辑处理器 / 工位许可证**：这是 Go 调度器最天才的设计！P 不是物理 CPU，而是**“允许一个 M 执行 Go 代码所需的上下文资源包”**，每个 P 自带一个**本地可运行队列（LRQ，Local Run Queue，最多存 256 个 G）**。
  - **关键数量**：P 的数量默认等于你的 CPU 逻辑核心数（由 `runtime.GOMAXPROCS(0)` 控制，比如 16 核电脑默认就有 16 个 P）。
  - **核心铁律**：**一个 M 必须绑定一个 P，才能执行 Go 代码！**（相当于厨师必须站到一个有案板的工位上才能炒菜）。

```mermaid
flowchart TB
    GRQ["全局运行队列 GRQ<br/>(Global Run Queue，加锁共享)"]

    subgraph Slot1["逻辑处理器 P0（工位 0）"]
        LRQ0["本地队列 LRQ0（无锁，最多 256 个 G）<br/>G3 -> G4 -> G5"]
        M0["OS 线程 M0（绑定 P0）"]
        G1["正在运行的 G1"]
        LRQ0 --> M0
        M0 --> G1
    end

    subgraph Slot2["逻辑处理器 P1（工位 1）"]
        LRQ1["本地队列 LRQ1（空闲！）"]
        M1["OS 线程 M1（绑定 P1）"]
        G2["正在运行的 G2"]
        LRQ1 --> M1
        M1 --> G2
    end

    Netpoller["网络轮询器 Netpoller<br/>(Linux epoll / Windows IOCP)"]
    SyscallM["OS 线程 M2（已与 P 解绑）<br/>正在等待慢速系统调用（如读磁盘/CGO）"]

    GRQ -.->|"本地队列空时批量领一批 G"| LRQ1
    LRQ0 -.->|"Work Stealing<br/>P1 偷走 P0 一半的 G"| LRQ1
    G1 -.->|"发起网络 HTTP/TCP 读写<br/>G1 挂到 Netpoller，M0 立刻切 G3"| Netpoller
    Netpoller -.->|"网络数据到达，重新放回队列"| GRQ
    Slot1 -.->|"若 G 陷入同步系统调用<br/>P0 立刻与阻塞的 M2 分手，找新 M 接班"| SyscallM
```

这张图里有 **5 个决定 Go 性能上限的核心机制**，我们逐个拆解：

#### 机制 1：为什么多加一层 P（而不是所有 M 直接去抢一个全局队列）？
- 如果没有 P，16 个 CPU 核心上的 16 个 M 每次拿新任务都要去抢同一个全局队列的互斥锁，锁竞争会让多核性能断崖式暴跌。
- 有了 P 之后，每个 P 都有自己的**无锁本地队列（LRQ）**，M0 优先只从自己的 P0 里拿 G，几乎零锁竞争，极大提升 CPU 缓存命中率！

#### 机制 2：Work Stealing（工作窃取）—— 绝不让任何核心闲着
- 假设 P1 手上的任务都干完了（LRQ1 空了），而 P0 的队列里还积压了 20 个 G。
- P1 会按以下顺序找活干：
  1. 先看**全局队列 GRQ** 有没有积压任务（为了防止全局队列饿死，其实每调度 61 次还会主动抽查一次 GRQ）。
  2. 再看**网络轮询器 Netpoller** 有没有刚收到网络回包的就绪 G。
  3. 如果都没有，随机挑一个还在忙的同伴（如 P0），**直接从对方本地队列里“偷”一半的 G 过来自己跑**！

#### 机制 3：为什么“看似阻塞”的网络 IO 不会卡死整个 Go 进程？（Netpoller 魔法）
这是前端工程师最容易困惑的一点：我在 Go 里写 `resp, err := http.Get(url)`，看起来明明是同步阻塞等响应啊，为什么同时发起 5 万个请求也不会把线程全堵死？
- **真相**：Go 标准库底层把所有网络 Socket 都设成了**非阻塞模式**，并交给了操作系统的多路复用引擎（Linux 下是 `epoll`，macOS 是 `kqueue`，Windows 是 `IOCP`），在 Go 里统称为 **Netpoller（网络轮询器）**。
- 当 `G1` 执行网络读取、但对端数据还没到时：
  1. Go 运行时把 `G1` 设为“等待网络事件”状态，挂到 Netpoller 上；
  2. **OS 线程 `M0` 完全不阻塞！** 它立刻从 `P0` 的本地队列拿起 `G3` 继续执行；
  3. 几毫秒后网络回包到达，Netpoller 收到内核通知，把 `G1` 重新标记为“可运行”放回队列，等某个空闲的 M 接着往下执行。
- **结论**：你写的是同步直观的代码，Go 底层帮你自动干了 Node.js / `asyncio` 异步事件驱动的全部脏活累活！

#### 机制 4：如果是真正阻塞 OS 线程的慢系统调用（Syscall，如读本地磁盘、调用 C 库 CGO）怎么办？（Hand Off 机制）
网络 IO 可以靠 Netpoller 绕开阻塞，但有些操作（例如同步磁盘文件读写或调用 C 语言动态库）会实打实地把操作系统线程 `M` 钉死在内核里等待。
- Go 调度器（后台监控线程 `sysmon`）发现 `M0` 卡在系统调用里出不来了，会立刻触发 **Hand Off（工位交接）**：
  - 让工位 `P0` 立刻和卡死的 `M0` **分手**！
  - `P0` 带着本地队列里剩下的 `G3、G4、G5`，去找一个空闲的新线程（或新建一个 `M_new`）绑定，继续全速干活！
  - 等原先的 `M0` 终于从系统调用返回后，如果找到空闲 P 就继续跑，找不到就把自己的 G 放回全局队列，自己去休眠池待命。
- **这就是为什么“单个 Goroutine 阻塞永远不会卡死其他 Goroutine”的根本答案！**

#### 机制 5：栈动态扩缩容 & 异步抢占调度
1. **2 KB 起步的动态栈**：OS 线程必须一开始就划出几 MB 内存防栈溢出，而 Goroutine 一开始只给 **2 KB**（约 500 个整数大小）。当函数调用层数加深、栈快不够用时，Go 运行时会自动申请一块 **2 倍大**的新栈，把旧栈内容拷贝过去并修正栈内指针；当函数返回栈空出来时，GC 期间还会把栈缩小还给系统。这也是为什么单机 32GB 内存轻松跑 10 万个 Goroutine（10 万 × 2 KB ≈ 200 MB）。
2. **基于信号的异步抢占（Go 1.14+）**：如果某个 Goroutine 写了个纯计算死循环 `for { x++ }`（既不做 IO 也不调函数），会霸占 CPU 吗？不会！Go 1.14 起引入了异步抢占机制，后台监控线程 `sysmon` 一旦发现某个 G 连续运行超过 **10 毫秒**，就会向它发抢占信号，强制把它切下来放回全局队列，把 CPU 让给其他等待中的 G。

---

### 3.4 完整可运行代码剖析：初识 `go` 关键字与 `sync.WaitGroup`

先看一段能亲眼验证 **并发启动、多核并行与异步执行顺序** 的完整代码（对应本任务配套实验 `docs/01-go-internals/labs/lab02-worker-pool/gmp_demo.go` 的核心逻辑）：

> **新概念先导（零黑箱）**：在下面的代码里你会看到 `sync.WaitGroup`。把它想象成**“导游手里的点名计数器”**：出发前知道有 5 个游客就 `wg.Add(5)`，每回大巴 1 个游客就 `wg.Done()`（计数减 1），大巴司机调用 `wg.Wait()` 原地等待直到计数器归零才发车。（第 `07` 篇会深入剖析 `sync` 全家桶底层原理，这里先掌握这 3 个方法即可。）

```go
package main

import (
	"fmt"
	"runtime"
	"sync"
	"time"
)

func main() {
	// 1. 查看当前机器的物理/逻辑 CPU 核心数，以及 Go 默认创建的逻辑处理器 P 的数量
	fmt.Printf("CPU 逻辑核数 (NumCPU): %d, 默认 P 数量 (GOMAXPROCS): %d\n",
		runtime.NumCPU(), runtime.GOMAXPROCS(0))

	// 2. 启动 5 个并发 Goroutine，并借助 WaitGroup 等它们全部完工
	//    如果没有 WaitGroup，main 函数一执行完，整个进程立刻退出，子 Goroutine 可能连一行都没来得及打印！
	var wg sync.WaitGroup

	start := time.Now()
	for i := 1; i <= 5; i++ {
		wg.Add(1) // 必须在 go 启动之前 Add，避免 Wait 先于 Add 执行产生竞态

		// 注意：Go 1.22+ 每次循环的 i 都是独立变量，不会像旧版 Go 或 JS var 那样全变成最后一个值
		go func(taskID int) {
			defer wg.Done() // 用 defer 保证无论正常返回还是提前 return，计数一定减 1，绝不死等

			// 模拟耗时 200ms 的 IO 请求：
			// 在 Go 里 time.Sleep 只会让当前 G 休眠，底层 M 线程立刻去跑别的 G，完全不阻塞其他任务！
			time.Sleep(200 * time.Millisecond)
			fmt.Printf("[Task %d] 完成于 %v\n", taskID, time.Since(start).Round(time.Millisecond))
		}(i)
	}

	// 主 Goroutine 阻塞等待所有 5 个子任务调用 Done()
	wg.Wait()
	fmt.Printf("5 个各耗时 200ms 的任务全部完成，总耗时仅约: %v（证明它们是并发推进的）\n",
		time.Since(start).Round(time.Millisecond))
}
```

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool
go run .
```

你会看到两个直接颠覆直觉的现象：
1. **输出顺序不是 1→2→3→4→5**：因为 5 个 G 被并行/并发调度，谁先醒来、谁先抢到标准输出是不确定的——**并发程序绝不能假设 Goroutine 的启动顺序等于完成顺序！**
2. **总耗时约 200ms，而不是 1000ms**：5 个 200ms 的任务叠加在一起只花了 1 份时间。

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：`main` 函数不等待子 Goroutine，程序静默“丢任务”退出
前端同学习惯了 Node.js 的特性：只要 Event Loop 里还有未完成的 `setTimeout` 或 `fetch`，Node 进程就不会退出。**但 Go 完全相反！** 在 Go 里，只要 `main()` 函数所在的**主 Goroutine** 执行到末尾返回，整个操作系统进程会**立刻被强制终止**，所有还在运行中的子 Goroutine 瞬间被“一刀切”杀掉，连 `defer` 都不会执行。

- **❌ 错误写法**：
  ```go
  func main() {
      go func() {
          fmt.Println("这条日志大概率永远不会打印出来！")
      }()
      // main 直接返回，子 Goroutine 还没被调度到，进程就已经结束了
  }
  ```
- **✅ 正确写法**：
  ```go
  func main() {
      var wg sync.WaitGroup
      wg.Add(1)
      go func() {
          defer wg.Done()
          fmt.Println("保证能完整执行完毕！")
      }()
      wg.Wait() // 显式等待子任务完成（生产环境还会配合 Channel 或 Context 优雅退出）
  }
  ```

### 坑 2：以为父函数的 `defer recover()` 能接住子 Goroutine 里的 `panic`
这是 Go 生产环境里造成**整个后端服务瞬间宕机（Crash Loop）**的头号元凶！每个 Goroutine 拥有**独立的调用栈**，父协程的 `recover()` 绝对拦不住子协程里爆发的 `panic`。

- **❌ 错误写法（上线必炸）**：
  ```go
  func handleRequest() {
      defer func() {
          if r := recover(); r != nil {
              fmt.Println("以为这里能兜底？其实根本接不住子协程的 panic！")
          }
      }()

      go func() {
          // 子 Goroutine 里一旦空指针解引用或数组越界，直接杀死整个后端进程！
          var m map[string]int
          m["crash"] = 1 // panic: assignment to entry in nil map
      }()
  }
  ```
- **✅ 正确写法（封装 `SafeGo` 兜底函数）**：
  ```go
  // 生产级实践：任何脱离请求框架（如 Gin 中间件）自行启动的后台 Goroutine，
  // 必须在子协程内部最顶层挂 defer recover()！
  func SafeGo(fn func()) {
      go func() {
          defer func() {
              if r := recover(); r != nil {
                  // 实际项目中这里会用 log/slog 记录 r 与 runtime/debug.Stack() 堆栈并上报监控
                  fmt.Printf("[RECOVERED] goroutine panic: %v\n", r)
              }
          }()
          fn()
      }()
  }
  ```

### 坑 3：看到 `go` 很便宜，就在循环里“无上限裸起” Goroutine（野协程爆炸）
很多刚从前端转来的人知道 Goroutine 只要 2KB，写接口时直接 `for _, item := range millionItems { go callDB(item) }`。
- **后果**：虽然 Go 运行时本身能抗住 10 万个 Goroutine，但你的**下游数据库（通常只有几十~几百个连接）**、**HTTP 连接池**和**文件描述符上限（ulimit）**会瞬间被打爆，内存里还会同时堆积 10 万份未释放的请求大对象导致 OOM。
- **正确做法**：永远要问自己一个架构问题——**“这个 Goroutine 的并发上限是多少？它什么时候、以什么方式退出？”** 下一篇 `06b` 的 **Worker Pool（工作池）** 就是专门解决这个问题的标准答案。

### 坑 4：盲目把 `GOMAXPROCS` 调成 1000 以为能提速
- **误区**：以为 P 越多跑得越快。
- **真相**：P 的最佳值就是**容器/宿主机实际分配到的 CPU 核数**。把 8 核机器的 `GOMAXPROCS` 强行设为 1000，只会导致操作系统疯狂在 1000 个线程之间做无意义的内核态上下文切换，性能不升反降！
- **容器部署冷知识**：在 Docker/Kubernetes 中（比如宿主机 64 核，但容器配额只给 2 核），Go 1.24 之前的版本默认按宿主机 64 核设置 `GOMAXPROCS`，过多线程抢占 2 核配额容易触发 Linux 容器 CPU 配额强制限流抖动（CFS Throttling），老版本生产环境常配合 `uber-go/automaxprocs` 自动对齐容器配额（Go 1.25+ 运行时已原生感知 cgroup CPU 配额）。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：什么时候该用 `go` 开新协程，什么时候不该？

| 场景 | 建议做法 | 原因与权衡 |
| :--- | :--- | :--- |
| **独立的并发 IO 请求**（如同时调 3 个下游微服务汇总数据） | ✅ 并发执行（配合限流/超时） | 总耗时从 `T1+T2+T3` 降至 `max(T1, T2, T3)`，收益巨大 |
| **几纳秒的极短纯内存计算**（如数组里每个数字乘以 2） | ❌ 直接同步循环即可 | 创建、调度、同步 Goroutine 的开销远大于计算本身，纯属负优化 |
| **库函数（Library）对外暴露 API** | ❌ **不要在库函数内部偷偷开野 Goroutine** | 遵循 Go 名言 **“Leave concurrency to the caller（把并发决策权留给调用方）”**；同步函数最容易测试和组合，调用方想并发自己加 `go` 即可 |
| **需要后台异步落盘/发通知** | ⚠️ 必须配合有限队列（Worker Pool）+ 优雅退出信号 | 绝不能 `go sendEmail()` 发完就不管，否则服务重启时正在发到一半的邮件会直接丢失 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI（ChatGPT / Claude / Cursor 等）帮你写 Go 并发代码，它最常埋下的 **3 个致命隐蔽坑**，你 Review 时必须一眼盯紧：
> 1. **裸 `go func()` 没有任何退出条件与 `recover()`**：AI 特别喜欢在 Handler 里顺手写一句 `go auditLog(req)` 就结束。审查必问：*“如果 `auditLog` 内部 panic 了整个服务是不是直接挂？如果下游慢了积压 10 万个协程怎么办？服务关闭时怎么等它写完？”*
> 2. **用 `time.Sleep(1 * time.Second)` 当并发同步手段**：AI 写示例和测试时经常偷懒用 `time.Sleep` 等子 Goroutine 跑完。在生产代码和单元测试里这是**严重反模式**（机器一卡测试就随机失败 Flaky Test），必须替换为 `sync.WaitGroup` 或 Channel 显式信号同步。
> 3. **`wg.Add(1)` 错写进 `go func()` 内部**：如果写成 `go func() { wg.Add(1); defer wg.Done() ... }()`，主协程可能瞬间冲到 `wg.Wait()` 时计数器还是 0，直接跳过等待！**铁律：`wg.Add(1)` 必须永远写在 `go` 关键字之前。**

---

## 6. 动手实验（Hands-on）

本篇对应 Mini-Lab 2 中的 **GMP 并发与轻量特性实测模块**（代码路径：[lab02-worker-pool/gmp_demo.go](./labs/lab02-worker-pool/gmp_demo.go)）。

- **实验目标**：
  1. 在你的本机亲眼观测 `runtime.NumCPU()` 与 `GOMAXPROCS`；
  2. 一键同时启动 **10,000 个 Goroutine**，实测创建并执行完成的总耗时与内存增量，验证 Goroutine 的 2KB 极轻量级特性；
  3. 分别对比**模拟 IO 等待（串行 vs 并发）**与**真实 CPU 密集素数计算（单核串行 vs 多核并行）**的真实耗时差距，直观体会 GMP 多核并行威力。
- **操作步骤（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool
  go run .
  go test -v -race -run TestGMP ./...
  ```
- **预期输出 / 验收标准**：
  - 看到 `=== Demo 1: GMP 调度与万级 Goroutine 轻量特性 ===` 打印出当前 CPU 核数、10,000 个 Goroutine 全部启动并结束仅需 **几十毫秒**，且堆内存增量远小于 10,000 个 OS 线程所需的数十 GB；
  - `go test -v -race -run TestGMP ./...` 100% PASS。

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理题**：某位前端同事说：“我在 Go 的 HTTP 接口处理函数里调用了一个耗时 500ms 的远程 RPC 接口，这行代码没有 `await`，那当前这条 OS 线程岂不是要傻等 500ms 才能服务下一个请求？”请你结合 **GMP + Netpoller** 的工作流程，用 3 步把他讲服。
2. **排障题**：线上服务某天凌晨突然整个进程崩溃重启，日志里只看到一行 `panic: runtime error: invalid memory address or nil pointer dereference`，但你明明在最外层的 HTTP 中间件里写了 `defer recover()`。最可能的原因是什么？该如何从架构规范上根治？
3. **架构权衡题**：你的机器是 8 核 CPU，现在有一个包含 1000 万个数字的切片要做纯数学平方求和（纯 CPU 计算，无任何 IO）。请问起 **8 个 Goroutine** 分片算快，还是起 **100,000 个 Goroutine** 每个算 100 个数字快？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（为什么同步写法不阻塞线程）**：
   - 第 1 步：Go 底层所有的网络 Socket 都被设为非阻塞模式，并注册到了操作系统的多路复用引擎（Linux `epoll` / Windows `IOCP`），即 Go 的 **Netpoller**。
   - 第 2 步：当处理该请求的 `G1` 发起网络等待时，Go 运行时把 `G1` 从当前线程 `M` 上摘下来挂到 Netpoller 等待名单中，**线程 `M` 根本不会阻塞**，而是立刻从工位 `P` 的本地队列里抓起下一个请求 `G2` 继续跑。
   - 第 3 步：500ms 后远程回包到达，Netpoller 唤醒 `G1` 放回可运行队列，由任意空闲 `M` 接手把剩下半截代码跑完。因此 8 条 OS 线程就能轻松同时挂起并服务数万个耗时 500ms 的并发请求。

2. **参考思路 2（中间件 `recover()` 为何失灵）**：
   - **根因**：某个业务代码在 HTTP 请求处理过程中用 `go func() { ... }()` 额外起了子 Goroutine（比如异步记录日志或发通知），而该子 Goroutine 内部发生了空指针 `panic`。由于每个 Goroutine 拥有独立调用栈，HTTP 中间件里的 `recover()` 只能接住主请求 Goroutine 的 panic，无法跨 Goroutine 捕获，于是直接触发整个 Go 进程退出。
   - **根治方法**：在团队规范和代码审查（及自建 `golangci-lint` 规则）中严禁业务代码裸写 `go func()`，统一封装带 `recover()` + 堆栈日志 + 指标告警的 `SafeGo(ctx, fn)` 或提交到统一的 Worker Pool 执行。

3. **参考思路 3（纯 CPU 任务的并发度选择）**：
   - **起 8 个 Goroutine（约等于 `GOMAXPROCS`）明显更快！**
   - **原因**：纯 CPU 计算没有任何 IO 等待，同一物理时刻最多只有 8 个 CPU 核心能真正执行指令。起 100,000 个 Goroutine 不仅无法增加任何额外算力，反而白白引入 10 万次协程创建、调度切换、内存栈分配以及共享结果汇总的锁/原子开销，还会破坏 CPU 缓存局部性（Cache Locality）。
   - **架构口诀**：**CPU 密集型任务的并发度 ≈ CPU 核数（`runtime.GOMAXPROCS(0)`）；IO 密集型任务的并发度取决于下游承载上限与延迟（通常远大于 CPU 核数，但依然必须设上限！）**。

</details>

---

> **下一篇**：学会了如何启动 Goroutine 后，最核心的问题立刻浮出水面——**多个 Goroutine 之间如何安全地传递数据和协同工作？** 欢迎进入 [06a — Channel 基础、阻塞死锁与 `select` 多路复用](./06a-channel-basics-and-select.md)。
