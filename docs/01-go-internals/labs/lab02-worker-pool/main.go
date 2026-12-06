package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

func main() {
	// 可选实验开关：亲眼见证单协程无缓冲 Channel 死锁报错
	if os.Getenv("DEMO_DEADLOCK") == "1" {
		TriggerClassicDeadlock()
		return
	}

	fmt.Println("==========================================================")
	fmt.Println(" Mini-Lab 2：GMP 调度、Channel/select 与 Worker Pool 实战")
	fmt.Println("==========================================================")

	runGMPDemo()
	runChannelDemo()
	runPatternsDemo()
	runWorkerPoolDemo()

	fmt.Println("\n全部演示安全执行完毕！（如需亲眼复现经典死锁，请设置 $env:DEMO_DEADLOCK=\"1\" 后运行）")
}

func runGMPDemo() {
	fmt.Println("\n=== Demo 1: GMP 调度与万级 Goroutine 轻量特性 ===")
	fmt.Printf("本机 CPU 逻辑核数 (NumCPU): %d | Go 默认 P 数量 (GOMAXPROCS): %d\n",
		runtime.NumCPU(), runtime.GOMAXPROCS(0))

	elapsed, completed, heapDeltaKB := MeasureGoroutineBurst(10_000)
	fmt.Printf("一键启动并完成 %d 个 Goroutine：耗时 %v，堆内存增量约 %d KB\n",
		completed, elapsed.Round(time.Millisecond), heapDeltaKB)

	serialDur, concurrentDur := CompareSerialVsConcurrent(5, 40*time.Millisecond)
	fmt.Printf("5 个各耗时 40ms 的模拟 IO 任务 -> 串行耗时: %v | 并发耗时: %v\n",
		serialDur.Round(time.Millisecond), concurrentDur.Round(time.Millisecond))

	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	sCount, pCount, sCPU, pCPU := CompareCPUBoundSerialVsParallel(300_000, workers)
	fmt.Printf("纯 CPU 素数统计 [2..300000]（结果=%d/%d）-> 单核串行: %v | %d 核并行: %v\n",
		sCount, pCount, sCPU.Round(time.Millisecond), workers, pCPU.Round(time.Millisecond))
}

func runChannelDemo() {
	fmt.Println("\n=== Demo 2: Channel 握手、缓冲排空与 select 多路复用 ===")
	events := DemoUnbufferedHandshake()
	fmt.Printf("无缓冲握手时序: %s\n", strings.Join(events, " -> "))

	drained, zeroVal, ok := DemoBufferedQueue()
	fmt.Printf("有缓冲关闭后排空读出: %v | 读空后再读结果: val=%d, ok=%v\n", drained, zeroVal, ok)

	// select + default 非阻塞限流示例
	smallQueue := make(chan string, 2)
	fmt.Printf("非阻塞入队尝试: #1=%v, #2=%v, #3(满载快速失败)=%v\n",
		TryEnqueue(smallQueue, "req-1"),
		TryEnqueue(smallQueue, "req-2"),
		TryEnqueue(smallQueue, "req-3"),
	)

	// select + time.NewTimer 超时控制示例
	slowCh := make(chan string, 1) // 缓冲 1 防止超时后子协程泄漏
	go func() {
		time.Sleep(80 * time.Millisecond)
		slowCh <- "迟到的响应"
	}()
	_, err := WaitWithTimeout(slowCh, 25*time.Millisecond)
	fmt.Printf("select 超时控制效果: %v\n", err)

	// nil Channel 动态禁用分支示例
	chA := make(chan string, 2)
	chB := make(chan string, 2)
	chA <- "A1"
	chA <- "A2"
	close(chA)
	chB <- "B1"
	close(chB)
	fmt.Printf("双通道合并（关闭后置 nil 防空转）: %v\n", MergeTwoChannelsUntilClosed(chA, chB))
}

func runPatternsDemo() {
	fmt.Println("\n=== Demo 3: Pipeline + Fan-out / Fan-in + Or-Done ===")
	done := make(chan struct{})
	defer close(done)

	// 1. 构造输入流 1..10
	nums := Generator(done, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	// 2. Stage 1：过滤出偶数 (2, 4, 6, 8, 10)
	evens := FilterStage(done, nums, func(n int) bool { return n%2 == 0 })

	// 3. Fan-out：启动 3 个并发 Worker 同时从 evens 抢读并做“慢平方计算”
	workerChannels := make([]<-chan int, 3)
	for i := 0; i < 3; i++ {
		workerChannels[i] = MapStage(done, evens, func(n int) int {
			time.Sleep(15 * time.Millisecond)
			return n * n
		})
	}

	// 4. Fan-in：汇聚 3 条通道为单条输出流
	merged := FanIn(done, workerChannels...)
	var out []int
	for v := range merged {
		out = append(out, v)
	}
	fmt.Printf("Pipeline + 3-Worker Fan-out/Fan-in 偶数平方结果（并发无序）: %v\n", out)
}

func runWorkerPoolDemo() {
	fmt.Println("\n=== Demo 4: 生产级 Worker Pool（限并发、背压、错误与 Panic 隔离） ===")
	done := make(chan struct{})
	defer close(done)

	urls := []string{
		"https://api.example.com/users",
		"https://api.example.com/orders",
		"https://api.example.com/timeout", // 模拟业务错误
		"https://api.example.com/products",
		"https://api.example.com/panic", // 模拟极端脏数据触发 panic
		"https://api.example.com/inventory",
		"https://api.example.com/metrics",
		"https://api.example.com/health",
	}

	const maxWorkers = 3
	const queueCap = 2 // 刻意设为很小的队列容量，直观体现有界背压

	// 使用并发安全的原子整数统计当前活跃与峰值并发数（原理解析见下一篇 07）
	var currentActive atomic.Int32
	var peakActive atomic.Int32

	start := time.Now()
	summary := ExecuteBatch(done, urls, maxWorkers, queueCap, func(job Job[string]) (string, error) {
		active := currentActive.Add(1)
		defer currentActive.Add(-1)
		recordMax(&peakActive, active)

		time.Sleep(30 * time.Millisecond)

		if strings.HasSuffix(job.Payload, "/timeout") {
			return "", errors.New("upstream 504 gateway timeout")
		}
		if strings.HasSuffix(job.Payload, "/panic") {
			panic("unexpected nil response body")
		}
		return fmt.Sprintf("200 OK (%s)", job.Payload), nil
	})

	fmt.Printf("共 %d 个任务（上限 %d Worker，队列容量 %d）：总耗时 %v | 实测峰值并发: %d | 成功: %d | 失败(含隔离 Panic): %d\n",
		len(urls), maxWorkers, queueCap, time.Since(start).Round(time.Millisecond),
		peakActive.Load(), summary.SuccessCount, summary.FailureCount)

	for _, r := range summary.Results {
		if r.Err != nil {
			fmt.Printf("  [Job #%d | Worker %d] ❌ 失败: %v\n", r.JobID, r.WorkerID, r.Err)
		} else {
			fmt.Printf("  [Job #%d | Worker %d] ✅ 成功: %s\n", r.JobID, r.WorkerID, r.Value)
		}
	}
}
