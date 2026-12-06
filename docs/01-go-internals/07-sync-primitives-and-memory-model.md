# 07 — 共享内存竞态、`sync` 原语全家桶与 Go 内存模型

> **所属阶段**：Stage 1B（并发编程核心）  
> **建议学习时长**：3 ~ 3.5 小时  
> **前置阅读**：[06b — 四大工程并发模式、背压思维与手写 Worker Pool](./06b-concurrency-patterns-and-worker-pool.md)  
> **下一篇**：[08 — `context.Context` 全链路取消与防 Goroutine 泄漏铁律](./08-context-propagation-and-lifecycle.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从**多核 CPU 缓存（L1/L2 Cache）与指令非原子性**的底层视角，讲清“为什么连一行最简单的 `count++` 在多协程下都会凭空丢数据（数据竞态 Data Race）”。
- [ ] 能够直观理解 Go 内存模型的 **Happens-Before（先行发生）** 保证，熟练使用 `go test -race` 抓出隐蔽并发 Bug 并逐行读懂 `WARNING: DATA RACE` 报警堆栈。
- [ ] 能够精准选用并正确编写 **`sync.Mutex`、`sync.RWMutex`、`sync.WaitGroup`、`sync.Once`、`sync.Pool`、`sync/atomic` 与 `golang.org/x/sync/errgroup`**，彻底避开值拷贝锁、重入死锁与 `sync.Pool` 脏数据泄露坑。
- [ ] 能够从零理解 **LRU Cache（最近最少使用缓存）** 的 `HashMap + 双向链表` O(1) 实现，解释“为什么 LRU 的 `Get()` 方法也不能用 `RWMutex.RLock()`”，并在 Mini-Lab 3 中亲手完成抓虫与修复。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在前端 JS（单线程 Event Loop）里，只要两行代码之间没有 `await`，这段同步代码就天生像“锁上了门”，绝对不会有第二个线程在半路插队篡改你的变量；但在多核并行的 Go 世界里，**32 个 CPU 核心可能在同一纳秒里同时读写内存里的同一个变量**——哪怕是一行看似原子、不可分割的 `count++`，在 CPU 眼里也被拆成了“读 → 加 1 → 写回”三步，随时会被另一个核心半路截胡覆盖！

| 并发状态保护维度 | TypeScript / JavaScript | Python（CPython） | Go（多核共享内存心智） |
| :--- | :--- | :--- | :--- |
| **`count++` 并发安全吗？** | 同步段内天然安全（单线程无抢占）；但跨 `await` 读写共享变量依然有逻辑竞态 | 虽然有 GIL，但在不同字节码指令切换时依然可能交错丢失更新 | **绝对不安全！** 必须通过 `sync.Mutex`、`sync/atomic` 或 Channel 显式同步 |
| **共享对象/字典并发写** | 单线程不存在底层内存撕裂 | `dict` 虽有局部 GIL 保护，但复合操作仍需 `threading.Lock` | 裸并发写 `map` 直接触发运行时 **`fatal error` 崩溃**；并发改结构体字段会触发不可预测的数据损坏 |
| **内存可见性与重排** | 几乎无需操心多核 CPU 缓存一致性 | 主要靠 `threading` 锁或队列同步 | 多核 CPU 各有私有 L1/L2 缓存 + 指令重排，**无同步原语的并发读写属于未定义行为** |
| **自动化抓竞态工具** | 无原生多核 Data Race 检测器 | 无原生线程级 Data Race 检测器 | **内置王牌兵器 `go test -race`**：运行期动态追踪每一次内存读写的并发冲突，精准指明行号！ |

---

## 3. 核心原理深度剖析

### 3.1 零基础图解：为什么多核 CPU 下 `1 + 1 = 1`？（数据竞态本质）

很多前端工程师第一次听说“数据竞态（Data Race）”时会疑惑：“我只是写了一句 `count++`，它难道不是一步完成的吗？”

**答案：不是！** 在真实的 CPU 硬件架构中，每个 CPU 核心旁边都有自己私有的超高速缓存（**L1 / L2 Cache**），而所有核心共享底层的**主内存（RAM）**。一行 Go 代码 `count++` 会被编译成至少 **3 条独立的机器指令**：
1. **LOAD（读）**：把主内存里的 `count` 加载到当前 CPU 核心的寄存器/L1 缓存；
2. **ADD（算）**：在寄存器里把值加 1；
3. **STORE（写回）**：把新值写回缓存与主内存。

当两个 Goroutine（G1 运行在 Core 0，G2 运行在 Core 1）**同时**执行 `count++` 时，灾难就发生了：

```mermaid
sequenceDiagram
    participant RAM as 主内存 (count = 0)
    participant C0 as Core 0 (Goroutine 1)
    participant C1 as Core 1 (Goroutine 2)

    C0->>RAM: 1. LOAD count -> 读到 0（存进 Core 0 寄存器）
    C1->>RAM: 1. LOAD count -> 也读到 0（存进 Core 1 寄存器！）
    Note over C0: 2. ADD: 0 + 1 = 1
    Note over C1: 2. ADD: 0 + 1 = 1
    C0->>RAM: 3. STORE count = 1
    C1->>RAM: 3. STORE count = 1（静默覆盖了 Core 0 的更新！）
    Note over RAM: 最终 count = 1（两次自增凭空丢了 1 次！）
```

这就是 **数据竞态（Data Race）** 的严格定义——以下 3 个条件**同时成立**即构成数据竞态：
1. 有 **2 个或以上**的 Goroutine 并发访问**同一块内存地址**；
2. 其中**至少有 1 个**是**写操作**；
3. 它们之间**没有任何显式同步手段**（锁、原子操作、Channel 通信等）来规定先后顺序。

> **更可怕的后果**：对于 `int` 顶多是少加几次；但如果发生竞态的是一个 **Slice（24 字节头：`Data/Len/Cap`）** 或 **Interface（16 字节头：`Type/Data`）**，一个核心改了一半指针、另一个核心读到半旧半新的“撕裂结构（Torn Read）”，程序就会直接出现诡异的野指针崩溃或把 A 用户的数据串成 B 用户的隐私！

---

### 3.2 内存模型与 Happens-Before（先行发生）直观原则

除了指令被拆成三步，现代 CPU 和编译器为了极致性能还会干两件事：
1. **多核缓存延迟同步**：Core 0 刚刚改完变量 `ready = true`，可能还暂存在 Core 0 的写缓冲区（Store Buffer）里，Core 1 此时去读依然看到旧值 `false`；
2. **指令重排（Reordering）**：只要单线程视角下结果不变，编译器和 CPU 可能会把互不依赖的两行赋值语句调换执行顺序！

看一个极易误判的经典反例：
```go
// ❌ 极其危险的“无锁标志位”写法！
var data int
var ready bool

// Goroutine 1:
data = 42
ready = true // CPU/编译器可能重排顺序，或 Core 2 先看到了 ready=true 却还没看到 data=42！

// Goroutine 2:
for !ready {}      // 死等（不仅有 Data Race，甚至可能因编译器优化永远死循环！）
fmt.Println(data)  // 可能打印出 0，而不是 42！
```

为了让人类工程师不必去背诵 Intel x86 和 ARM 不同的底层 CPU 内存屏障指令，Go 官方定义了 **Go 内存模型（The Go Memory Model）**，核心只浓缩为一句话——**Happens-Before（先行发生）关系**：
> 如果事件 A **Happens-Before** 事件 B，那么 Go 保证：A 在时间上一定先于 B 执行，且 **A 对内存所做的所有修改，对 B 100% 完整可见**（自动插入底层硬件内存屏障，禁止跨越边界乱序重排）。

日常开发只需牢记这 **5 条黄金 Happens-Before 保证**：

| 同步原语 | Happens-Before 保证（A 一定先于 B 且修改对 B 完全可见） |
| :--- | :--- |
| **`go` 启动** | 执行 `go fn()` 之前的全部内存写入 **先行发生于** `fn` 开始执行 |
| **Channel 通信** | 无缓冲/有缓冲 Channel 上的一次**发送完成** **先行发生于** 对应的那次**接收完成**；`close(ch)` **先行发生于** 接收到关闭零值 |
| **`sync.Mutex` / `RWMutex`** | 第 `n` 次 `mu.Unlock()` **先行发生于** 第 `n+1` 次 `mu.Lock()` 成功返回 |
| **`sync.WaitGroup`** | 所有子协程的 `wg.Done()` **先行发生于** 主协程的 `wg.Wait()` 返回 |
| **`sync.Once`** | `once.Do(f)` 内部唯一那次 `f()` 执行完毕 **先行发生于** 任何协程的 `once.Do(f)` 返回 |

---

### 3.3 抓虫神器：`go test -race` 原理与报警读报指南

你绝不应该靠肉眼去猜代码有没有 Data Race——Go 工具链直接内置了基于 Google **ThreadSanitizer（TSan）** 的运行时竞态检测器，只要在编译、运行或测试时加上一个 **`-race`** 标志即可：
```powershell
go test -v -race ./...
```

#### 它是怎么抓虫的？（通俗原理）
开启 `-race` 后，Go 编译器会在你程序的**每一次内存读/写指令前后自动插桩**。程序跑起来后，运行时会为每块内存记录“最近有哪些 Goroutine 在什么同步逻辑时钟（Vector Clock，就像给每个协程配了一本记录同步先后顺序的记事本）下读过或写过它”。一旦发现**两个没有 Happens-Before 关系的协程对同一内存产生了“写-写”或“读-写”交叠**，立刻拉响血红色警报！

#### 手把手读懂一份典型的 `WARNING: DATA RACE` 报告
```text
==================
WARNING: DATA RACE
Write at 0x00c00012a030 by goroutine 8:         <-- 案发现场 1：8 号协程正在写这个地址
  example.com/lab03.(*BuggyLRU).Put()
      .../lru_buggy.go:48 +0x124                <-- 精确到出错文件和行号！

Previous read at 0x00c00012a030 by goroutine 7: <-- 案发现场 2：7 号协程此前刚无锁读过同一地址
  example.com/lab03.(*BuggyLRU).Get()
      .../lru_buggy.go:31 +0x88                 <-- 另一半冲突的精确行号！

Goroutine 8 (running) created at:               <-- 谁启动了 8 号协程
  example.com/lab03.TestBuggyLRU.func1()
      .../lab03_test.go:42 +0x90
==================
```
读报 3 秒口诀：**先看 `Write at ...` 是哪一行，再看 `Previous read/write at ...` 是哪一行，最后问自己：“这两行访问同一个共享字段，为什么它们之间没有共用同一把锁或原子操作？”**

> **必须牢记的 `-race` 两条边界**：
> 1. **它只检测“实际跑到的代码路径”**：如果你的单元测试全是单线程串行调函数，`-race` 什么也抓不出来！必须写出真正多线程并发读写交叠的压测型单元测试，`-race` 才能显威；
> 2. **性能开销**：`-race` 会让内存占用增加 **5~10 倍**、CPU 耗时增加 **2~20 倍**，因此它用于**本地测试、CI 流水线（强制门禁！）和预发布灰度抽检**，通常不直接全量上线高吞吐生产集群。

---

### 3.4 `sync` 全家桶与 `atomic` / `errgroup` 深度精讲

#### 1. `sync.Mutex`（互斥锁）—— 最稳妥的共享状态保护伞
- **核心心智**：把需要保持一致性的多个字段和锁封装在同一个结构体里，每次读写共享状态前 `mu.Lock()`，下一行立刻 `defer mu.Unlock()`。
- **Go 特色铁律**：
  1. **零值直接可用**：结构体里直接声明 `mu sync.Mutex`，不需要 `make` 或初始化函数；
  2. **不可重入（Non-Reentrant）**：与 Java 的 `synchronized` 不同，Go 的 `Mutex` **不能**在同一个 Goroutine 里嵌套加锁两次！如果 `func A()` 加了锁再调用同样会 `mu.Lock()` 的 `func B()`，**立刻永久死锁**！解决方案是把内部逻辑拆成不加锁的私有辅助方法 `bLocked()`（以 `Locked` 后缀提醒调用者“进来前你必须已经拿好锁”）；
  3. **临界区尽量短**：锁只用来保护内存读写，**绝对不要抱着锁去发 HTTP 请求、查数据库或 `time.Sleep`**！

#### 2. `sync.RWMutex`（读写锁）—— 读多写少场景的性能放大器
- **规则**：允许多个读协程同时持有 `RLock()` 并行读；但只要有一个写协程请求 `Lock()`，新来的读请求必须排队等待写锁完成（防止写操作被源源不断的读操作“饿死”）。
- **三大铁律**：
  1. **只适合“读远多于写”（如 90% 以上读，例如内存配置表、路由表）**：`RWMutex` 内部维护原子读计数，在读少写多或临界区极短时，开销反而略高于普通 `Mutex`；
  2. **严禁“读锁升级写锁”**：持有 `RLock()` 时直接调用 `Lock()` 会 **100% 永久死锁**！必须先 `RUnlock()`，再 `Lock()`，而且拿到 `Lock()` 后必须**重新检查条件（Double-Check）**，因为释放读锁的缝隙里可能有别的协程改了数据！
  3. **只要改了任意指针/字段，就不是纯读！** 最经典的反面教材就是本实验的 **LRU Cache**：调用 `Get(key)` 时不仅读了 `map`，还会把命中的链表节点挪到表头（修改双向链表的前后指针），因此 `Get` 本质上是**写操作**，绝不能用 `RLock()`！

#### 3. `sync.WaitGroup`（并发编排倒计时门闩）
- 在 `05` 和 `06b` 里已经实战过，这里补充两个血泪细节：
  - **绝对禁止把 `WaitGroup` 按值传给函数**：`func worker(wg sync.WaitGroup)` 会拷贝出一份全新的计数器，子协程调 `wg.Done()` 减的是副本，外面的 `wg.Wait()` 永远等不到归零直接死锁！**必须传指针 `*sync.WaitGroup`**；
  - 计数器一旦变成负数（`Done()` 调用次数多于 `Add()`），立刻触发 `panic: sync: negative WaitGroup counter`。

#### 4. `sync.Once`（并发安全的一次性初始化）
假设你需要懒加载一个全局数据库连接池或重型正则解析器，很多初学者会尝试手写双检锁（Double-Checked Locking）：
```go
// ❌ 极其危险！外层无锁读 instance 与内层有锁写 instance 构成 Data Race！
if instance == nil {
    mu.Lock()
    if instance == nil {
        instance = initHeavyResource()
    }
    mu.Unlock()
}
```
**✅ Go 生产级标准解法：使用经典 `sync.Once` 或 Go 1.21+ `sync.OnceValue`**！
```go
// 经典写法（阅读存量 Go 项目必见）：用 once.Do 包裹初始化逻辑
var (
	cfgOnce sync.Once
	cfgInst *AppConfig
)

func GetConfigClassic() *AppConfig {
	cfgOnce.Do(func() {
		cfgInst = loadConfigFromDisk()
	})
	return cfgInst
}

// 现代简洁写法（Go 1.21+ 推荐）：一行写出绝对线程安全、高性能且自带返回值的并发懒加载单例！
var getConfig = sync.OnceValue(func() *AppConfig {
	return loadConfigFromDisk()
})

// 哪怕 1000 个 Goroutine 同时调用 getConfig()：
// 1. loadConfigFromDisk() 全局严格只执行 1 次；
// 2. 其余 999 个协程会自动阻塞等待这 1 次执行完毕后再拿到完全初始化好的指针（Happens-Before 保证）！
```
> **注意一个小细节**：如果 `once.Do(f)` 内部执行失败（或返回错误），`Once` 依然认为“已经执行过 1 次了”，下次不会重试！如果你的初始化可能因为网络抖动失败并需要重试，请改用 `sync.Mutex` + 显式 `initialized bool` 标志位。

#### 5. `sync.Pool`（临时对象复用池 —— GC 减压阀）
在高并发 Web 服务中，如果每个请求都要 `new(bytes.Buffer)` 拼 JSON，每秒 5 万 QPS 就会制造海量短命堆对象，把垃圾回收器（GC）累得气喘吁吁。`sync.Pool` 为每个逻辑处理器 **P** 维护了一个无锁本地复用池，用完放回，下个请求直接拿来复用：
```go
var bufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func formatPayload(msg string) string {
	// 1. 从池中借出一个 Buffer（若池空则自动调用 New 创建）
	buf := bufPool.Get().(*bytes.Buffer)
	// 2. 归还前必须 Reset() 清空旧内容！且不要把异常膨胀的超大 Buffer 放回池子（防内存滞留）
	defer func() {
		if buf.Cap() <= 64*1024 { // 超过 64KB 的巨型 Buffer 丢弃交给 GC 回收，避免永久占内存
			buf.Reset()
			bufPool.Put(buf)
		}
	}()

	buf.WriteString("prefix:")
	buf.WriteString(msg)
	return buf.String() // 返回独立 string 拷贝，安全归还 buf
}
```
> **切勿误用**：`sync.Pool` **绝对不是数据库连接池**！因为每次触发 GC 时，运行时随时可能把 `sync.Pool` 里的闲置对象全部清空回收，它只适用于**随时可以销毁重建的无状态临时缓冲区**。

#### 6. `sync/atomic`（硬件级无锁原子操作）
对于**单个**计数器、状态开关、或整块只读配置的原子指针切换，用 `sync.Mutex` 略显沉重。Go 1.19+ 提供了极其易用的强类型原子包装类型（告别旧版容易写错的裸指针 `atomic.AddInt64(&x, 1)`）：
- `atomic.Int64` / `atomic.Uint64`：`Add(1)`、`Load()`、`Store(v)`、`CompareAndSwap(old, new)`；
- `atomic.Bool`：常用于标记服务是否已关闭（`closed.CompareAndSwap(false, true)` 确保关闭逻辑只跑一次）；
- `atomic.Pointer[T]`：热更新全局配置神器——新配置在后台拼装好后，一行 `cfgPtr.Store(newCfg)` 原子切换，所有读协程一行 `cfgPtr.Load()` **完全零锁开销**读取最新配置！

> **选型红线**：一旦涉及 **2 个或以上相互关联的变量**（例如“余额减 100 的同时流水加 1 条”或“写 Map 的同时移动链表节点”），**千万不要幻想用多个 `atomic` 拼在一起解决并发**，老老实实上一把 `sync.Mutex`！

#### 7. `golang.org/x/sync/errgroup`（并发扇出聚合与 Fail-Fast 神器）
对比原生 `sync.WaitGroup`，在后端业务中我们经常遇到这样的需求：**“同时并发查用户信息、订单列表、会员积分 3 个下游 RPC；只要其中任意 1 个报错，立刻通知另外 2 个取消并把错误返回给前端，且最多并发不超过 5 个。”**

如果全用 `WaitGroup` + `Channel` 手写要写三四十行；用 Go 官方扩展库 **`errgroup`** 只需 15 行，干净得像艺术品：
```go
import "golang.org/x/sync/errgroup"

func fetchDashboard(ctx context.Context, userID int) error {
	// WithContext 会派生一个子 Context：任意一个子任务返回非 nil error，gCtx 立刻被取消！
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(5) // 可选：直接限制最大并发度为 5，瞬间变成轻量级 Worker Pool！

	var profile string
	var orders []string

	g.Go(func() error {
		var err error
		profile, err = queryProfile(gCtx, userID)
		return err
	})

	g.Go(func() error {
		var err error
		orders, err = queryOrders(gCtx, userID)
		return err
	})

	// 等待全部子任务结束，并返回第一个发生的非 nil 错误
	if err := g.Wait(); err != nil {
		return err
	}
	_, _ = profile, orders
	return nil
}
```
> **注意 `errgroup` 的一个隐蔽特性**：`g.Wait()` 结束后，即使全部子任务都成功没有报错，`gCtx` 也会自动进入已取消状态，因此**切勿在 `g.Wait()` 返回后把 `gCtx` 继续传给其他后续逻辑使用**！

---

### 3.5 实战试金石：零基础讲透并发 LRU Cache

在 Mini-Lab 3 中，我们要亲手用 `-race` 抓虫并修复一个经典的后端组件——**LRU Cache（Least Recently Used，最近最少使用淘汰缓存）**。

如果你此前没写过 LRU，花 1 分钟看懂它的精妙数据结构组合：
- **业务目标**：缓存总容量只有 `capacity`（例如最多存 1000 条热点数据）。每当有新数据写入且缓存满了，自动淘汰**最久没有被访问过**的那一条；并且 `Get(key)` 和 `Put(key, val)` 的时间复杂度都必须是 **O(1)**！
- **数据结构黄金搭档**：
  1. **哈希表 `map[K]*list.Element`**：实现 **O(1)** 瞬间按 `key` 找到数据节点；
  2. **双向链表 `*list.List`（标准库 `container/list`）**：链表头部永远存放**刚刚被访问/写入的最新热点**，链表尾部永远存放**最久没碰过的最冷数据**。移动节点到头部（`MoveToFront`）和删掉尾部节点（`Remove(Back())`）全都是 **O(1)**！

```mermaid
flowchart LR
    subgraph HashMap["哈希表 items: map[K]*list.Element (O(1) 定位)"]
        M1["key: 'u1'"]
        M2["key: 'u2'"]
        M3["key: 'u3'"]
    end

    subgraph DList["双向链表 order: container/list (O(1) 调整顺序与淘汰)"]
        direction LR
        H["链表头 (最新热点)<br/>entry{u2, val2}"] <--> Mid["entry{u1, val1}"] <--> T["链表尾 (最冷，满时淘汰)<br/>entry{u3, val3}"]
    end

    M1 -.-> Mid
    M2 -.-> H
    M3 -.-> T
```

**看清并发下的致命危险**：
- 调用 `Get("u3")` 时，除了查 `items["u3"]`，还必须执行 `order.MoveToFront(elem)` 把 `u3` 挪到链表头——**这同时修改了链表多个节点的前后指针！**
- 调用 `Put("u4", val4)` 且满载时，既要操作链表头部插入、尾部删除，又要向 `items` Map 里写入新键、删除旧键！
- 所以如果不加 **`sync.Mutex`**（或者错误地给 `Get` 加了 `RWMutex.RLock()`），只要有两个 Goroutine 并发调用 `Get`/`Put`，轻则触发 `-race` 报警和链表指针断裂，重则直接触发 `fatal error: concurrent map read and map write` 进程闪退！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：按值传递包含 `sync.Mutex` 或 `sync.WaitGroup` 的结构体（锁彻底失效！）
- **❌ 错误写法**：
  ```go
  type Counter struct {
      mu sync.Mutex
      n  int
  }
  // ❌ 值接收者！每次调用 Inc() 都会把整把锁拷贝一份副本，每个协程锁的是自己的副本，完全没互斥！
  func (c Counter) Inc() {
      c.mu.Lock()
      defer c.mu.Unlock()
      c.n++
  }
  ```
- **✅ 正确写法**：
  ```go
  // ✅ 必须使用指针接收者 (*Counter)！且在 CI 中强制运行 go vet ./...（copylocks 会立刻抓出值拷贝锁）
  func (c *Counter) Inc() {
      c.mu.Lock()
      defer c.mu.Unlock()
      c.n++
  }
  ```

### 坑 2：持有锁期间发起网络 IO / 数据库查询（把并发服务锁成单线程）
- **❌ 错误写法**：
  ```go
  mu.Lock()
  defer mu.Unlock()
  val, ok := cache[key]
  if !ok {
      // 💥 致命性能灾难：远程查库耗时 200ms，期间所有其他用户的内存缓存读取全部堵死在门外！
      val = fetchFromDBOverNetwork(key)
      cache[key] = val
  }
  ```
- **✅ 正确写法**：
  - 锁内只做纯内存读取并**立刻解锁**；耗时 IO 放在锁外执行；写回缓存时再短暂加锁写入（更高级的防并发重复回源方案 `singleflight` 将在 Stage 3 `04a` 详解！）。

### 坑 3：同一 Goroutine 嵌套加锁（重入死锁）或读锁升级写锁
- **❌ 错误写法**：
  ```go
  func (s *Store) GetOrSet(k string, v int) int {
      s.mu.RLock()
      defer s.mu.RUnlock()
      if val, ok := s.data[k]; ok {
          return val
      }
      // 💥 死锁！当前协程还拿着 RLock 没释放，直接去抢写锁 Lock，自己把自己锁死！
      s.mu.Lock()
      s.data[k] = v
      s.mu.Unlock()
      return v
  }
  ```
- **✅ 正确写法**：
  - 显式释放 `s.mu.RUnlock()` 后再 `s.mu.Lock()` + `defer s.mu.Unlock()`，并**再次检查 `if val, ok := s.data[k]; ok`**（Double-Check）避免覆盖并发写入的新值。

### 坑 4：`sync.Pool` 归还前忘记 `Reset()` 导致“跨请求隐私数据泄露”
- **❌ 错误写法**：
  ```go
  buf := bufPool.Get().(*bytes.Buffer)
  defer bufPool.Put(buf) // 💥 没调 buf.Reset()！下个用户从池里借出 buf 会接着上个用户的敏感数据继续拼！
  ```
- **✅ 正确写法**：
  - 放回前必须 `buf.Reset()`（且对异常超大容量的 buffer 做上限裁剪丢弃，防止单个 50MB 大请求永久霸占池内存）。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：Go 并发同步原语选型决策矩阵

| 场景需求 | 首选工具 | 关键权衡说明 |
| :--- | :--- | :--- |
| 保护多字段结构体 / Map / 双向链表等共享状态 | **`sync.Mutex`** | 默认首选，心智最简单、无重入/升级纠结、微秒级极快 |
| 90% 以上纯读（不修改任何内部指针/统计字段）+ 少量写 | **`sync.RWMutex`** | 只有基准测试证明读竞争显著时才从 `Mutex` 切换 |
| 单个整型计数器 / 布尔开关 / 热更新只读配置指针 | **`sync/atomic`** | 硬件级无锁指令，性能天花板；严禁跨多变量拼接使用 |
| 全局一次性懒加载 | **`sync.Once` / `sync.OnceValue`** | 零竞态、免手写双检锁；失败需重试时改用 `Mutex` |
| 并发扇出多个子任务 + 需要收集错误 + 任一失败即取消 | **`errgroup.Group`** | 远比手写 `WaitGroup` + `errCh` 简洁可靠，且自带 `SetLimit` |
| 持续数据流转、背压排队、所有权转移 | **Channel + Worker Pool** | 详见 `06a` & `06b` |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 写 Go 并发缓存或共享状态代码，请务必死盯以下 **3 个高频隐蔽 Bug**：
> 1. **在 LRU / 带统计字段的缓存 `Get()` 中乱用 `RWMutex.RLock()`**：AI 看到方法名叫 `Get` 就条件反射加 `RLock()`，完全忘了方法里偷偷写了 `c.hits++` 或 `c.list.MoveToFront(elem)`——上线一跑 `-race` 立刻红灯！
> 2. **把包含 `sync.Mutex` 的结构体按值返回或作为值接收者方法**：AI 经常生成 `func NewCache() Cache`（返回结构体值）后又在某个辅助函数里传值拷贝，导致锁拷贝隐患；坚持返回指针 `*Cache` 并对所有方法用指针接收者，同时 CI 强制跑 `go vet ./...`。
> 3. **以为 `errgroup.WithContext` 里的 `gCtx` 在 `g.Wait()` 之后还能继续用**：AI 偶尔会把 `gCtx` 复用到 `g.Wait()` 后面的数据库写操作里，结果因为 `g.Wait()` 返回时 `gCtx` 已被自动 cancel，导致后续查询每次必报 `context canceled`！

---

## 6. 动手实验（Hands-on）：用 `-race` 亲手抓虫并发 LRU Cache

本篇与下一篇 `08` 共同配套 **Mini-Lab 3（[lab03-concurrent-lru](./labs/lab03-concurrent-lru/README.md)）**。

- **实验目标**：
  1. 先开启故障开关运行无锁版 `BuggyLRU`，**亲眼在终端看到 `-race` 打印出血红色的 `WARNING: DATA RACE` 与精准冲突行号**；
  2. 运行全量修复版 `SafeLRU`（`sync.Mutex` + `container/list`）与 `sync.Once` / `sync.Pool` / `atomic` / `errgroup` 演示，验证 `go test -v -race ./...` 100% 通过。
- **操作步骤（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab03-concurrent-lru

  # 步骤 1：故意开启竞态复现开关，亲眼见证 -race 抓虫报错！（预期 FAIL 并输出 WARNING: DATA RACE）
  $env:RUN_BUGGY_RACE="1"; go test -v -race -run TestBuggyLRU_ReproduceDataRace ./...
  Remove-Item Env:RUN_BUGGY_RACE

  # 步骤 2：运行完整安全版演示与全量 -race 单元测试（预期 100% PASS）
  go run .
  go vet ./...
  go test -v -race ./...
  ```
- **预期输出 / 验收标准**：
  - 步骤 1 终端明确打印 `WARNING: DATA RACE` 并同时指出 `lru_buggy.go` 中的并发读写行号；
  - 步骤 2 `go vet ./...` 与 `go test -v -race ./...` 全部 100% PASS，且展示裸 `count++` 丢失计数 vs `atomic.Int64` 精准计数的直观对比。

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障题**：同事写了一个内存缓存，为了“优化性能”，他在 `Get(key)` 里用了 `mu.RLock()`，里面除了查 `map` 之外还顺手写了一句 `c.hitCount++` 来统计缓存命中次数。这段代码有什么严重隐患？不把 `RLock()` 改成 `Lock()` 的前提下，如何 1 行修好它？
2. **原理题**：为什么很多团队在 CI 里既跑 `go test ./...` 又强制跑 `go test -race ./...`，而且就算 `-race` 全部通过了，资深架构师依然不敢说“我的程序绝对没有 Data Race”？
3. **架构权衡题**：你正在写一个日调用量 10 亿次的高并发配置读取组件（每 5 分钟从配置中心拉取一份新的只读结构体 `*Config` 整体替换，平时每秒有 50 万次并发读取）。在 `sync.Mutex`、`sync.RWMutex` 和 `atomic.Pointer[Config]` 三种方案中，你会选哪一个？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（`RLock` 里的 `hitCount++` 竞态）**：
   - **隐患**：多个读协程可以**同时**进入 `RLock()` 临界区，导致多个协程同时无互斥地执行 `c.hitCount++`，构成经典的写-写 Data Race！
   - **1 行修复**：将 `hitCount` 字段的类型从普通 `int64` 改为 **`atomic.Int64`**，把 `c.hitCount++` 改为 `c.hitCount.Add(1)`！这样 `Get()` 里只剩真正的纯读 + 硬件原子计数，依然可以安全保留 `RLock()`。（注意：这仅适用于普通 Map 缓存；若是 LRU Cache 因为要改双向链表指针，仍必须用 `sync.Mutex`！）

2. **参考思路 2（`-race` 的动态覆盖边界）**：
   - `-race` 是**动态运行时检测工具**，而非静态代码证明工具。如果某段包含竞态的分支（例如错误兜底分支、缓存过期淘汰分支）在单元测试里压根没被多协程同时跑到，`-race` 就永远不会报警！
   - **工程对策**：给并发组件写单测时，必须刻意构造多协程高并发交叉读写（覆盖正常路径 + 淘汰路径 + 取消/错误路径），并在 CI 中强制跑 `go test -race -count=3 ./...` 增加并发交错概率。

3. **参考思路 3（极高读频、极低写频的配置热更新）**：
   - **首选 `atomic.Pointer[Config]`（Copy-On-Write 不可变快照替换）！**
   - **原因**：50 万 QPS 并发读时，即使是 `RWMutex.RLock()` 也会让所有 CPU 核心反复修改同一把锁内部的原子读者计数变量，引发严重的 **CPU 缓存行抖动（Cache Line Contention，多核 CPU 按 64 字节一块同步缓存，高频写同一计数器会导致各核反复作废彼此缓存，拖慢吞吐）**；而 `atomic.Pointer[Config]` 的 `Load()` 只需一条纯只读原子加载指令，零写竞争、零锁争用。只要遵守铁律——**放入指针后的 `*Config` 永远只读不改，更新时构造一份全新 `*Config` 对象再 `Store` 替换**——就能同时做到极致性能与绝对线程安全。

</details>

---

> **下一篇**：解决了“多核共享内存不打架”之后，还剩 Go 并发编程的最后一块、也是贯穿整个后端微服务与 AI 网关的基石拼图——**如何优雅地控制成百上千个 Goroutine 的超时、级联取消与生命周期，彻底消灭 Goroutine 泄漏？** 欢迎进入 [08 — `context.Context` 全链路取消与防 Goroutine 泄漏铁律](./08-context-propagation-and-lifecycle.md)。
