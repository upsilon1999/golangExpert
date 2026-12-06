# 06b — 四大工程并发模式、背压思维与手写 Worker Pool

> **所属阶段**：Stage 1B（并发编程核心）  
> **建议学习时长**：3 ~ 3.5 小时  
> **前置阅读**：[06a — Channel 基础、阻塞死锁与 `select` 多路复用](./06a-channel-basics-and-select.md)、[03b — Go 泛型机制与工程克制使用准则](./03b-generics-and-practical-patterns.md)  
> **下一篇**：[07 — 共享内存竞态、`sync` 原语全家桶与 Go 内存模型](./07-sync-primitives-and-memory-model.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够讲透后端高并发架构的核心护城河——**背压（Backpressure）**，并能在**阻塞反压**、**快速失败降级**与**危险的无限缓冲**三种策略间做出正确架构权衡。
- [ ] 能够从零手写一个生产级 **Worker Pool（固定并发工作池）**，同时具备**并发度上限控制、有界队列背压、结果与错误聚合、提前取消无 Goroutine 泄漏**四大能力。
- [ ] 能够用 Go 泛型与 Channel 组合实现 **Pipeline（流式流水线）**、**Fan-out / Fan-in（扇出/扇入）** 与 **Or-Done（可取消消费封装）** 三大经典并发模式。
- [ ] 能够一眼识破并规避并发模式中最隐蔽的两大杀手：**“同协程先塞满 jobs 再收 results”引发的环路死锁**，以及**“提前取消时忘记在发送侧监听退出信号”引发的 Goroutine 永久泄漏**。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在前端或脚本编程里，你习惯顺手写 `await Promise.all(urls.map(fetch))`；当 `urls` 有 10 个时丝滑无比，但当后端业务突然传进来 **50,000 个 URL** 时，无上限的 `Promise.all` 会瞬间打出 5 万个并发请求，直接把自己和下游数据库一起干翻！而在 Go 后端工程中，**绝不允许无界并发**——我们用 **Worker Pool** 把并发度焊死在安全红线内，用 **Pipeline + Fan-out/Fan-in** 让海量数据像汽车装配线一样以恒定低内存持续流过系统。

| 架构诉求 | TypeScript / JavaScript 常见做法 | Python 常见做法 | Go 工程化并发模式 |
| :--- | :--- | :--- | :--- |
| **限制最大并发数** | 借助第三方库 `p-limit` / `p-queue` 排队控制 | `asyncio.Semaphore(N)` 或 `ThreadPoolExecutor(max_workers=N)` | **Worker Pool（固定数量 Goroutine + 有缓冲 `jobs` 通道）**，天然支持多核与背压 |
| **大数据集分步变换** | 链式 `arr.map().filter()`（把全量数据一次装进内存）或 Node `Transform` Stream | 生成器 `yield` 串联（单线程惰性求值） | **Pipeline（多阶段 Goroutine + Channel）**：恒定内存流式处理 + 多阶段并行重叠 |
| **慢阶段横向扩容** | 较难直接在单线程提速 CPU 步骤 | 多进程池 `Pool.map` | **Fan-out / Fan-in**：把瓶颈阶段横向复制成 N 个并发 Worker，再汇总结果流 |
| **级联取消与防泄漏** | `AbortController` + `signal.aborted` | `Task.cancel()` + `CancelledError` | **`done <-chan struct{}` 广播关闭 + Or-Done 封装**（第 `08` 篇升级为标准 `context.Context`） |

---

## 3. 核心原理深度剖析

### 3.1 后端架构师第一课：什么是背压（Backpressure）？

在进入具体代码前，我们必须先透彻理解一个贯穿整个后端与分布式系统（从 Worker Pool、HTTP 流式代理、消息队列 Redpanda 到 LLM SSE 网关）的顶级架构概念——**背压（Backpressure，又称反压）**。

#### 生活类比：网红奶茶店的“出杯瓶颈”
假设你的奶茶店只有 4 名店员（**消费者，Consumer**），每分钟最多做 10 杯奶茶；突然门口排起了 5,000 人的长队（**上游生产者，Producer**），每秒涌入 100 张订单。如果系统什么保护都不做，你会面临 3 种截然不同的命运：

| 应对策略 | 奶茶店对应做法 | 后端系统表现 | 适用场景与结论 |
| :--- | :--- | :--- | :--- |
| **1. 无限缓存（Unbounded Buffer）** | 来多少单全收，小票无限堆满柜台直到把店埋了 | 内存里的切片/无界队列无限膨胀，**几分钟内直接 OOM 进程崩溃**，所有待处理任务全丢！ | ❌ **生产环境绝对禁区**（任何队列必须有容量上限！） |
| **2. 阻塞反压（Blocking Backpressure）** | 柜台只放 **20 个排队卡槽**（有缓冲 Channel）。槽满了就让点单员**暂停收新单**，直到后厨做完 1 杯腾出空槽再继续收！ | 上游生产者被迫降速至与下游消费能力匹配，**系统内存永远恒定、零丢单、极度稳定** | ✅ 离线批量处理、数据 ETL、爬虫、本项目一 **`GoPulse` 压测引擎** |
| **3. 快速失败 / 丢弃降级（Drop / Shed Load）** | 柜台 20 个槽一满，直接对新顾客说“今日爆单请稍后再试”（`select + default` 立即返回错误） | 保住当前排队的 20 单极速出杯，不让整条上游链路被拖慢雪崩 | ✅ 面向用户的实时高并发 HTTP API（返回 `429 Too Many Requests`）、非核心埋点日志上报 |

**一句话记住 Go 里实现背压的秘密**：
> 一个**容量有界的有缓冲 Channel（`make(chan Job, queueSize)`）**，天生就是最简洁的背压阀门——队列未满时吸收突发毛刺，队列写满时用阻塞（或 `select + default` 拒绝）把下游的压力精准传导回上游！

---

### 3.2 模式一：Worker Pool（带背压与错误聚合的固定工作池）

假设我们要批量抓取或检测 10,000 个 URL，如果直接起 10,000 个 Goroutine 会打爆本机端口和目标服务器。使用 **Worker Pool**，我们只启动固定数量（比如 `workerCount = 10`）的 Worker 协程，共享同一条有界 `jobs` 传送带。

```mermaid
flowchart LR
    Prod["上游生产者<br/>逐条投递任务"] -->|"受 queueSize 限制<br/>满时触发阻塞背压"| Jobs["有界任务通道<br/>jobs: make(chan Job, queueSize)"]
    Done["取消信号广播通道<br/>done: chan struct{}<br/>close(done) 瞬间通知全体"] -.->|"监听退出防泄漏"| Prod
    Done -.->|"监听退出防泄漏"| W1
    Done -.->|"监听退出防泄漏"| W2
    Done -.->|"监听退出防泄漏"| W3

    subgraph Pool["固定数量 Worker Pool（并发上限 = N）"]
        W1["Worker 1"]
        W2["Worker 2"]
        W3["Worker N"]
    end

    Jobs --> W1
    Jobs --> W2
    Jobs --> W3

    W1 --> Res["结果与错误汇聚通道<br/>results: chan Result"]
    W2 --> Res
    W3 --> Res

    Pool -.->|"协调协程 wg.Wait() 完毕后<br/>统一执行 close(results)"| Res
    Res --> Collector["下游结果聚合器<br/>按 JobID 收集值与 Error"]
```

#### 设计一个生产级 Worker Pool 必须攻克的 4 个关键细节
1. **谁负责关闭 `jobs`？** 上游提交完最后一个任务后 `close(jobs)`（遵循“谁写谁关”）。所有 Worker 的读循环感知到 `jobs` 关闭且读空后自然退出。
2. **谁负责关闭 `results`？** 因为有 N 个 Worker 并发往 `results` 写数据，**绝对不能让单个 Worker 关闭 `results`**！必须单独起一个轻量协调协程：等 `wg.Wait()` 确认 N 个 Worker 全部退休后，再安全地执行一次 `close(results)`。
3. **如何收集每个任务的错误？** 不要丢弃错误，也不要因为第 3 个任务失败就直接粗暴中断所有其他任务（除非业务要求 Fail-Fast）。把 `Result` 设计为结构体 `{JobID, Value, Err}`，让下游调用方统一统计成功数、失败列表或触发提前取消。
4. **如何做到“提前取消时零 Goroutine 泄漏”？（最容易漏掉的细节！）**
   - 假如消费方刚拿到 1 个致命错误就决定放弃剩下 9,999 个任务，于是 `close(done)` 离开函数，**不再继续读取 `results`**。
   - 此时如果 Worker 里写的是裸发送 `results <- res`，正在运行的 N 个 Worker 就会因为没人读 `results` 而**全部永久卡死泄漏**！
   - **正确做法**：Worker 在**读任务**和**发结果**两个阻塞点上，都必须用 `select` 同时监听 `<-done`！

> **前置衔接说明**：本篇中我们刻意使用最原生的 `done <-chan struct{}` 来表达取消信号，让你零魔法、彻底看透底层通道广播原理；到了第 `08` 篇学习标准库 **`context.Context`** 时，你会发现 `ctx.Done()` 的返回值类型**正是 `<-chan struct{}`**，到时可以 100% 无缝替换！

#### 完整可运行的核心代码剖析（详见 `lab02-worker-pool/worker_pool.go`）

```go
package main

import (
	"fmt"
	"sync"
)

// Job 表示一个待处理的任务单元
type Job[T any] struct {
	ID      int
	Payload T
}

// Result 封装单个任务的执行结果或错误（调用方可通过 JobID 关联回原始任务）
type Result[R any] struct {
	JobID    int
	WorkerID int
	Value    R
	Err      error
}

// RunWorkerPool 启动固定并发度、带背压与取消防泄漏机制的 Worker Pool。
// 参数说明：
//   - done:        只读退出信号通道；外部 close(done) 后所有 Worker 立即停止并清理退出
//   - jobs:        只读任务流通道（由上游负责写入并在结束后 close）
//   - workerCount: 最大并发 Worker 数量（硬性并发度上限）
//   - fn:          具体业务处理函数
func RunWorkerPool[T any, R any](
	done <-chan struct{},
	jobs <-chan Job[T],
	workerCount int,
	fn func(Job[T]) (R, error),
) <-chan Result[R] {
	if workerCount <= 0 {
		workerCount = 1
	}

	// results 使用与 workerCount 相当的适度缓冲，减少 Worker 回传结果时的瞬时等待
	results := make(chan Result[R], workerCount)
	var wg sync.WaitGroup

	for w := 1; w <= workerCount; w++ {
		wg.Add(1)
		workerID := w
		go func() {
			defer wg.Done()
			for {
				// 1. 优先非阻塞检查取消信号（双重检查技巧，避免 select 随机抽中 jobs）
				select {
				case <-done:
					return
				default:
				}

				// 2. 等待新任务，或随时响应取消信号
				select {
				case <-done:
					return
				case job, ok := <-jobs:
					if !ok {
						// jobs 已被上游关闭且全部消费完毕，正常功成身退
						return
					}

					// 3. 安全执行业务函数（捕获 panic，防止单个脏任务打垮整条 Worker 池甚至整个进程）
					val, err := safeExecute(fn, job)
					res := Result[R]{
						JobID:    job.ID,
						WorkerID: workerID,
						Value:    val,
						Err:      err,
					}

					// 4. 关键防泄漏：发送结果时也必须同时监听 <-done！
					//    若调用方已提前退出不再读 results，Worker 会立刻感知并退出，绝不卡死！
					select {
					case results <- res:
					case <-done:
						return
					}
				}
			}
		}()
	}

	// 5. 独立协调协程：等全部 Worker 退出后，唯一一次关闭 results，通知下游消费循环结束
	go func() {
		wg.Wait()
		close(results)
	}()

	return results
}

// 利用 00b 学过的命名返回值 (val R, err error)，让 defer recover() 能把子任务 panic 转为普通 error 返回
func safeExecute[T any, R any](fn func(Job[T]) (R, error), job Job[T]) (val R, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("worker panic on job %d: %v", job.ID, r)
		}
	}()
	return fn(job)
}
```

---

### 3.3 模式二：Pipeline（流式处理流水线）

假设你要处理一个 10 GB 的日志文件：读入行 → 过滤掉非错误行 → 解析 JSON 提取字段 → 聚合统计。
- **传统切片批量思维**：先一次性把 10 GB 全读进 `[]string`，再 `filter` 生成一个 2 GB 新切片，再 `map` 生成新结构体切片……内存直接飙爆！
- **Go Pipeline 思维**：把处理过程拆成串联的若干个**阶段（Stage）**，每个阶段都是一个**“吃进一个 `<-chan`，吐出一个 `<-chan`”**的独立函数。数据像水流一样逐条流过整条管道，任意时刻留在内存里的只有寥寥几条数据，内存占用恒定为 **O(1)**！

```mermaid
flowchart LR
    Gen["Generator<br/>逐条生产数据"] -->|"chan int"| S1["Stage 1: Filter<br/>过滤偶数"]
    S1 -->|"chan int"| S2["Stage 2: Transform<br/>平方变换"]
    S2 -->|"chan int"| Sink["Sink 消费端<br/>取前 5 条后 close(done)"]
    Sink -.->|"广播取消信号 done"| Gen
    Sink -.->|"广播取消信号 done"| S1
    Sink -.->|"广播取消信号 done"| S2
```

每个 Stage 的标准签名与防泄漏骨架高度一致：
```go
// Generator 将切片流式推送到只读通道（支持通过 done 提前中止）
func Generator[T any](done <-chan struct{}, items ...T) <-chan T {
	out := make(chan T)
	go func() {
		defer close(out)
		for _, item := range items {
			select {
			case <-done:
				return
			case out <- item:
			}
		}
	}()
	return out
}

// MapStage 通用流式变换阶段：吃进 in 通道，经 fn 变换后送出 out 通道
func MapStage[In any, Out any](done <-chan struct{}, in <-chan In, fn func(In) Out) <-chan Out {
	out := make(chan Out)
	go func() {
		defer close(out)
		for v := range OrDone(done, in) { // 配合下面 3.5 的 OrDone，写起来清爽极了！
			select {
			case <-done:
				return
			case out <- fn(v):
			}
		}
	}()
	return out
}
```
> **优雅组合效果**：下游只要写 `stream := MapStage(done, FilterStage(done, Generator(done, data...), isEven), square)`，就能把多道工序像乐高一样拼在一起；如果消费端只要前 3 条结果就提前 `close(done)`，整条上游链路会在微秒内级联安全撤退，**零 Goroutine 泄漏**！

---

### 3.4 模式三：Fan-out / Fan-in（扇出与扇入）

在 Pipeline 里，如果其中某个阶段（比如 `Stage 2：调用 AI 模型或做高耗时加密计算`）比前后阶段慢 10 倍，整条流水线就会被这一个慢环节拖垮。

解决办法非常直观——**给瓶颈工序多雇几个工人并行干，干完再合回一条传送带**：
- **Fan-out（扇出）**：启动 `N` 个独立的 Goroutine，**同时从同一个上游 `in` Channel 抢读数据**并行计算，各自产出一条结果 Channel（组成 `[]<-chan T`）。
  - *为什么多个协程可以直接同时读同一个 `in` Channel 而不用自己加锁？* 因为 Go 的 Channel 底层自带互斥锁和等待队列，一条数据只会被恰好 1 个 Worker 抢走，天然实现并发安全的动态负载均衡！
- **Fan-in（扇入）**：把这 `N` 条结果 Channel 合并汇聚成 **1 条** 统一的 `out` Channel，供下游继续按普通流水线消费。

```mermaid
flowchart LR
    In["上游单条通道 in"] --> W1["慢阶段 Worker 1"]
    In --> W2["慢阶段 Worker 2"]
    In --> W3["慢阶段 Worker 3"]

    W1 -->|"ch1"| Merge["Fan-in 汇聚器<br/>为每路起转发协程 + wg.Wait() 关 out"]
    W2 -->|"ch2"| Merge
    W3 -->|"ch3"| Merge

    Merge --> Out["下游统一单条通道 out"]
```

**Fan-out（扇出）与 Fan-in（扇入）的完整接线与泛型实现**（注意看 `wg.Wait()` 为什么必须放在独立 Goroutine 里！）：
```go
// 1. Fan-out（扇出）：同时启动 3 个 MapStage Worker，共同从同一条上游通道 evens 抢读任务！
//    Go Channel 天然并发安全，每条数据只会被其中 1 个 Worker 抢走，自动实现负载均衡。
workerChannels := make([]<-chan int, 3)
for i := 0; i < 3; i++ {
	workerChannels[i] = MapStage(done, evens, slowSquareFn)
}

// 2. Fan-in（扇入）：把 3 条各自输出的结果通道重新汇聚成一条统一通道 merged
merged := FanIn(done, workerChannels...)
for v := range merged {
	fmt.Println("收到并行计算结果:", v)
}
```

```go
// FanIn 将多条只读通道汇聚为一条统一的只读通道（支持 done 提前取消防泄漏）
func FanIn[T any](done <-chan struct{}, channels ...<-chan T) <-chan T {
	out := make(chan T)
	var wg sync.WaitGroup

	// multiplex 负责把单条输入通道的数据持续搬运到公共 out 通道
	multiplex := func(c <-chan T) {
		defer wg.Done()
		for v := range OrDone(done, c) {
			select {
			case <-done:
				return
			case out <- v:
			}
		}
	}

	wg.Add(len(channels))
	for _, c := range channels {
		go multiplex(c)
	}

	// ⚠️ 关键：必须异步等待 wg.Wait() 后再 close(out)！
	// 如果直接在这里同步调 wg.Wait()，函数永远无法把 out 返回给调用方去读，必然瞬间死锁！
	go func() {
		wg.Wait()
		close(out)
	}()

	return out
}
```
> **注意顺序特性**：经过 Fan-out / Fan-in 并行加速后，输出元素的**到达顺序不再保证与输入顺序一致**（跑得快的 Worker 先交卷）。如果业务要求严格保序，请在数据体里携带自增序号 `JobID`，由汇聚端按 `JobID` 排序或放入 `results[jobID]` 对应槽位！

---

### 3.5 模式四：Or-Done 模式（封装取消样板代码）

回想一下：每当你想从某个只读通道 `in` 读数据，同时又想在 `done` 关闭时立刻撤退，你本来必须写出下面这段极其繁琐、又容易写漏 `ok` 判断的样板代码：
```go
// 每次读通道都要手写一遍，极其容易出错
loop:
for {
    select {
    case <-done:
        break loop
    case v, ok := <-in:
        if !ok {
            break loop
        }
        process(v)
    }
}
```

**Or-Done 模式** 把这段脏活累活一次性封装成一个极简泛型代理函数，让你在所有业务和流水线阶段里重新享受丝滑的 `for v := range OrDone(done, in)`：

```go
// OrDone 将只读通道 c 包装为“可随时响应 done 取消退出”的新通道。
// 一旦 c 被关闭，或者 done 被关闭，返回的 valStream 都会立刻关闭并安全释放内部协程。
func OrDone[T any](done <-chan struct{}, c <-chan T) <-chan T {
	valStream := make(chan T)
	go func() {
		defer close(valStream)
		for {
			select {
			case <-done:
				return
			case v, ok := <-c:
				if !ok {
					return
				}
				// 拿到 v 后转发给下游时，同样要同时监听 <-done，防止下游已离开导致卡死！
				select {
				case valStream <- v:
				case <-done:
					return
				}
			}
		}
	}()
	return valStream
}
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：初学者写 Worker Pool 的 90% 头号死锁——“同协程先塞满 jobs，再读 results”
请仔细看下面这段“表面上天衣无缝，实则必触发 `deadlock!`”的代码：

- **❌ 错误写法（环路死锁 Pipeline Deadlock）**：
  ```go
  jobs := make(chan Job[int], 2) // 有界队列容量为 2（触发背压）
  results := RunWorkerPool(done, jobs, 2, processFn) // 2 个 Worker，results 缓冲为 2

  // 假设这里一口气往 jobs 里塞 20 个任务：
  // 1. 前 2 个被 Worker 领走，结果放进 results（results 满了！缓冲 2/2）；
  // 2. 下 2 个被 Worker 领走算完，但往 results 写时阻塞（因为主协程还没开始读 results！）；
  // 3. 再下 2 个填满 jobs 缓冲区（jobs 满了！缓冲 2/2）；
  // 4. 主协程塞第 7 个任务时被 jobs 阻塞 -> 主协程等 Worker，Worker 等主协程读 results -> 死锁！
  for i := 1; i <= 20; i++ {
      jobs <- Job[int]{ID: i, Payload: i}
  }
  close(jobs)

  for res := range results { // 主协程永远走不到这一行！
      fmt.Println(res)
  }
  ```
- **✅ 正确写法（提交任务放在独立 Goroutine，边生产边消费！）**：
  ```go
  jobs := make(chan Job[int], 2)
  results := RunWorkerPool(done, jobs, 2, processFn)

  // 让生产者与消费者并发运行，整条有界背压管道畅通流转！
  go func() {
      defer close(jobs)
      for i := 1; i <= 20; i++ {
          select {
          case <-done:
              return
          case jobs <- Job[int]{ID: i, Payload: i}:
          }
      }
  }()

  for res := range results {
      fmt.Println(res)
  }
  ```

### 坑 2：只在接收处监听 `<-done`，漏掉发送处的 `<-done`（幽灵 Goroutine 泄漏）
- **❌ 错误写法**：
  ```go
  select {
  case <-done:
      return
  case job, ok := <-jobs:
      if !ok { return }
      res := doWork(job)
      results <- res // 💥 致命漏洞：如果消费者刚才 close(done) 走了，Worker 将在这里永生阻塞！
  }
  ```
- **✅ 正确写法**：
  - 记住一条死规则：**在支持取消的并发管道中，任何一次可能阻塞的 Channel 发送（`ch <- v`）或接收（`<-ch`），都必须放进 `select` 里并列一个 `case <-done:` 分支！**

### 坑 3：Fan-in 里把 `wg.Wait()` 写在返回 `out` 之前导致瞬间死锁
- **❌ 错误写法**：
  ```go
  // 同步等待全部搬运协程结束，但搬运协程都在等调用方拿到 out 后开始读数据 -> 死锁！
  wg.Wait()
  close(out)
  return out
  ```
- **✅ 正确写法**：
  - 必须包进 `go func() { wg.Wait(); close(out) }()` 后，立即把 `out` 返回给调用方开始消费。

### 坑 4：过度设计——为极小、极快的纯内存操作强行套用 5 层 Channel Pipeline
- **误区**：以为只要用了 Pipeline + Fan-out 代码就显得很高级。
- **真相**：每次通过 Channel 传递一个元素都需要经历锁操作与调度开销（几十到上百纳秒）。如果你的处理逻辑只是把 1,000 个整数加 1，普通 `for` 循环只要 **1 微秒**，强行套 4 层 Pipeline + Fan-out 反而要花 **2 毫秒**（慢 2000 倍！）。
- **正确姿势**：**批处理（Batching）或只在 IO / 重计算阶段使用并发模式**——比如把 1,000 条日志打包成 1 个 Batch 送进 Channel，而不是逐字节、逐字符走 Channel！

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：四大并发模式怎么选？

| 业务特征 | 首选模式 | 为什么？ |
| :--- | :--- | :--- |
| 有一批独立任务（调接口、发邮件、压测请求、图片转码），需要严格控并发、收集错误 | **Worker Pool** | 结构最清晰、并发上限可控、支持背压与统一错误聚合 |
| 数据量大到无法一次进内存（读大文件/流式 ETL/大批量清洗），需要多道串联工序 | **Pipeline** | 内存占用 O(1)，各阶段清晰解耦且并发流水推进 |
| Pipeline 中仅某 1 道耗时工序成为瓶颈 | **Fan-out / Fan-in** | 只横向扩容慢阶段，不浪费其他快阶段的资源 |
| 只需要同时并发发 3~5 个已知的固定 RPC 请求，任一失败全部取消 | **`errgroup.Group`**（详见第 `07` 篇） | 比自己手写 Channel + WaitGroup 代码量少一半、更不易漏关通道 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 写“一个带并发限制的 Go Worker Pool”，请立刻按这 **3 个检查点** 逐行审计，90% 的 AI 初稿至少中招 1 个：
> 1. **检查任务投递方式**：AI 经常写出先同步 `for _, j := range allJobs { jobs <- j }` 再 `for r := range results` 的“半成品”，在测试数据只有 3 条时刚好被缓冲兜住不报错，一上线来 100 条任务立刻 **Deadlock 宕机**！
> 2. **检查取消路径的发送阻塞**：盯着每一行 `results <- ...` 和 `jobs <- ...`！只要它没有包在 `select { case ...: case <-done: }` 里，业务一触发早退或超时取消，后台就会疯狂堆积泄漏的僵尸 Goroutine。
> 3. **检查 Worker 内部是否有 `panic` 隔离**：如果第 5 个任务因为上游数据异常触发了 `nil` 指针 `panic`，Worker Pool 里如果没做 `defer recover()`，整个微服务进程直接崩掉，连其余正常的 999 个请求都被陪葬。

---

## 6. 动手实验（Hands-on）：Mini-Lab 2 完整实战

现在请你亲手运行并剖析本任务完整落地的 **Mini-Lab 2（`docs/01-go-internals/labs/lab02-worker-pool/`）**！

它包含 4 个递进式实战模块：
1. `gmp_demo.go`：万级 Goroutine 轻量实测 & 并发 vs 串行对比；
2. `channel_demo.go`：无缓冲握手、有缓冲队列、`select` 超时控制、`nil` 通道动态禁用、可选死锁复现；
3. `patterns.go`：泛型实现的 `Generator` / `OrDone` / `FilterStage` / `MapStage` / `FanIn` 完整流水线；
4. `worker_pool.go`：支持**固定并发度上限、有界缓冲背压、Panic 隔离、结果与错误聚合、提前取消零泄漏**的工业级 Worker Pool。

- **操作步骤（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool

  # 1. 运行交互式演示，观察 GMP、Channel、Pipeline/Fan-in、Worker Pool 背压与取消完整输出
  go run .

  # 2. 执行静态代码检查（检查常见并发/语法隐患）
  go vet ./...

  # 3. 执行全量自动化测试（开启数据竞态检测 -race）
  #    测试会自动验证：真实并发度绝不超过 workerCount、背压确实阻塞上游、取消后 Goroutine 数量回落无泄漏！
  go test -v -race ./...
  ```
- **预期输出 / 验收标准**：
  - `go vet ./...` 零警告通过；
  - `go test -v -race ./...` 全部测试用例 100% PASS，明确看到最大峰值并发数受控、错误被精准聚合、提前取消后 `runtime.NumGoroutine()` 未发生泄漏增长。

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障题**：在你的 `Worker Pool` 压测中，你设置了 `workerCount = 5`、`jobs` 缓冲 `queueSize = 10`，共投递 1,000 个任务。如果在第 20 个任务返回了一个严重鉴权失败错误（`401 Unauthorized`）后，主协程决定立刻停止剩余 980 个任务并退出函数。请你用自己的话画出或口述：**如果不做任何 `done` 信号处理，会发生哪两处 Goroutine 永久泄漏？**
2. **架构预演题（直通项目一 `GoPulse`！）**：很快我们要在 `M1-T5` 亲手打造纯标准库高并发 HTTP 压测引擎 **`GoPulse`**（支持 `-c 50` 并发数、`-n 10000` 总请求数、`--rate 500` QPS 限速、Ctrl+C 优雅停止并打印报告）。结合本篇所学，请勾勒出 `GoPulse` 核心引擎会用到哪些并发组件？（提示：想想任务发射器、Worker Pool、结果统计器、退出信号如何串联。）
3. **权衡题**：假设你的在线 Web 接口收到用户的异步导出大报表请求，后端用了一个固定 4 协程的 Worker Pool，任务队列容量 `queueSize = 100`。现在队列已经排满 100 个导出任务了，第 101 个用户点击了“导出”按钮。此时你应该让 HTTP 接口**阻塞等待入队（阻塞反压）**，还是用 `select + default` **立刻返回 `429 系统繁忙请稍后再试`（快速失败）**？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（两处泄漏点）**：
   - **泄漏点 A（上游生产者协程）**：主协程退出后不再消费 `results`，很快 5 个 Worker 被堵在发结果上不再从 `jobs` 拿任务；接着 `jobs` 缓冲区 10 个槽被塞满，负责把剩下 980 个任务塞进 `jobs` 的生产者 Goroutine 将永远阻塞在 `jobs <- job` 上无法退出！
   - **泄漏点 B（5 个 Worker 协程 + 协调关闭协程）**：5 个 Worker 算完手头任务往 `results <- res` 写数据时，因为主协程已离开不再读 `results`，缓冲写满后全部永久阻塞；连带等待 `wg.Wait()` 的协调协程也永远醒不过来！
   - **彻底根治**：生产者写 `jobs`、Worker 读 `jobs` 与写 `results` 三处全部纳入 `select` 并监听 `<-done`，主协程退出前 `defer close(done)`，所有协程瞬间优雅退场。

2. **参考思路 2（`GoPulse` 压测引擎并发蓝图）**：
   - **任务发射器（Producer + 限速）**：按 `-n`（总数）或 `-d`（持续时长）产生压测工单，如果设置了 `--rate` 则通过定时令牌控制发射节奏，推入有界 `jobs` Channel，同时监听 Ctrl+C 对应的取消信号；
   - **Worker Pool（并发度 `-c`）**：启动 `-c` 个固定 Worker，复用同一个调优后的 `http.Client`，不断从 `jobs` 拉取工单发 HTTP 请求，把单次状态码、耗时、错误封装进 `Result` 写入 `results` Channel；
   - **单一汇总协程（Collector）**：只用 1 个汇总协程 `for res := range results` 累加成功/失败数与耗时分位数（P50/P95/P99）——因为只有 1 个协程写统计数据，连互斥锁都省了（典型的“用通信共享内存”！）；
   - **优雅停机**：按 Ctrl+C 触发退出信号 → 发射器停止发新任务并关闭 `jobs` → Worker 跑完手头请求自动退出 → 协调协程关闭 `results` → 汇总协程吐出最终压测报告！

3. **参考思路 3（在线接口优先快速失败）**：
   - **应选择 `select + default` 快速失败（返回 `429 Too Many Requests` 或友好排队提示）！**
   - **原因**：HTTP 请求是面向真人的实时连接，客户端和反向代理（如 Nginx）都有超时时间（通常 30~60 秒），且每个挂起的 HTTP 连接都在消耗服务端内存、Goroutine 与文件描述符。如果让第 101 ~ 10,000 个 HTTP 请求全阻塞死等在入队处，很快整个网关的 HTTP 连接数就会耗尽，导致连正常的首页查询接口也一起雪崩！快速失败能守住系统可用性底线，前端拿到 `429` 后还能清晰提示用户“当前导出人数较多，请 1 分钟后重试”。

</details>

---

> **下一阶段预告**：到目前为止，我们一直遵循“通过 Channel 通信来共享内存”。但在真实的 Go 后端开发里（如高并发内存缓存、连接池计数、单例初始化），**直接多个 Goroutine 共享同一块内存**同样无处不在！在 **Stage 1B（下）** 的 [07 — 共享内存竞态、`sync` 原语全家桶与 Go 内存模型](./07-sync-primitives-and-memory-model.md) 中，我们将亲手用 `go test -race` 抓出多核 CPU 下的幽灵数据竞态！
