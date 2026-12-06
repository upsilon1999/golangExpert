package main

import (
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGMP_BurstParallelismAndSafeGo(t *testing.T) {
	// 1. 验证万级 Goroutine 全部准确完成
	_, completed, _ := MeasureGoroutineBurst(10_000)
	if completed != 10_000 {
		t.Fatalf("expected 10000 completed goroutines, got %d", completed)
	}

	// 2. 验证模拟 IO 阻塞时并发显著快于串行（证明单个 G 阻塞不卡死其他 G）
	serialDur, concurrentDur := CompareSerialVsConcurrent(5, 25*time.Millisecond)
	if concurrentDur >= serialDur {
		t.Fatalf("expected concurrent (%v) to be faster than serial (%v)", concurrentDur, serialDur)
	}

	// 3. 验证纯 CPU 密集素数统计多核并行结果与串行 100% 一致
	sCount, pCount, _, _ := CompareCPUBoundSerialVsParallel(100_000, 4)
	if sCount != pCount || sCount != 9592 {
		t.Fatalf("expected 9592 primes up to 100000, got serial=%d parallel=%d", sCount, pCount)
	}

	// 4. 验证 SafeGo 能接住子协程 panic 而不崩溃测试进程
	panicCh := make(chan any, 1)
	SafeGo(func() {
		panic("boom inside child goroutine")
	}, func(r any) {
		panicCh <- r
	})

	got, err := WaitWithTimeout(panicCh, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("expected SafeGo to capture panic, got err: %v", err)
	}
	if got != "boom inside child goroutine" {
		t.Fatalf("unexpected panic value: %v", got)
	}
}

func TestChannel_UnbufferedBufferedAndSelect(t *testing.T) {
	// 1. 无缓冲面对面握手
	events := DemoUnbufferedHandshake()
	if len(events) != 3 || !strings.Contains(events[1], "接力棒-A") {
		t.Fatalf("unexpected handshake events: %v", events)
	}

	// 2. 有缓冲关闭后先排空再返回零值与 ok=false
	drained, zeroVal, ok := DemoBufferedQueue()
	if len(drained) != 3 || drained[0] != 10 || drained[1] != 20 || drained[2] != 30 {
		t.Fatalf("unexpected drained values: %v", drained)
	}
	if zeroVal != 0 || ok {
		t.Fatalf("expected (0, false) after closed empty channel, got (%d, %v)", zeroVal, ok)
	}

	// 3. select + default 非阻塞入队
	q := make(chan int, 2)
	if !TryEnqueue(q, 1) || !TryEnqueue(q, 2) {
		t.Fatal("expected first two enqueues to succeed")
	}
	if TryEnqueue(q, 3) {
		t.Fatal("expected third enqueue on full buffer to fail fast")
	}

	// 4. select + time.NewTimer 成功与超时分支
	fastCh := make(chan string, 1)
	fastCh <- "ok"
	v, err := WaitWithTimeout(fastCh, 100*time.Millisecond)
	if err != nil || v != "ok" {
		t.Fatalf("expected fast value 'ok', got (%q, %v)", v, err)
	}

	slowCh := make(chan string, 1)
	_, err = WaitWithTimeout(slowCh, 15*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}

	// 5. nil Channel 动态禁用分支，双通道完整合并
	chA := make(chan int, 2)
	chB := make(chan int, 2)
	chA <- 1
	chA <- 3
	close(chA)
	chB <- 2
	chB <- 4
	close(chB)

	merged := MergeTwoChannelsUntilClosed(chA, chB)
	sort.Ints(merged)
	expected := []int{1, 2, 3, 4}
	if len(merged) != len(expected) {
		t.Fatalf("expected %v, got %v", expected, merged)
	}
	for i := range expected {
		if merged[i] != expected[i] {
			t.Fatalf("at %d: expected %d, got %d", i, expected[i], merged[i])
		}
	}
}

func TestPatterns_PipelineFanOutFanInAndOrDoneNoLeak(t *testing.T) {
	// 1. 验证 Pipeline + Fan-out / Fan-in 完整正确性
	done := make(chan struct{})
	nums := Generator(done, 1, 2, 3, 4, 5, 6, 7, 8)
	evens := FilterStage(done, nums, func(n int) bool { return n%2 == 0 })

	workers := make([]<-chan int, 3)
	for i := 0; i < 3; i++ {
		workers[i] = MapStage(done, evens, func(n int) int {
			return n * 10
		})
	}
	merged := FanIn(done, workers...)

	var got []int
	for v := range merged {
		got = append(got, v)
	}
	close(done)

	sort.Ints(got)
	want := []int{20, 40, 60, 80}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}

	// 2. 验证 Or-Done 提前取消后整条上游链路零 Goroutine 泄漏
	baseGoroutines := runtime.NumGoroutine()

	cancelDone := make(chan struct{})
	infiniteIn := make(chan int)
	go func() {
		defer close(infiniteIn)
		for i := 1; ; i++ {
			select {
			case <-cancelDone:
				return
			case infiniteIn <- i:
			}
		}
	}()

	stage := MapStage(cancelDone, infiniteIn, func(n int) int { return n * 2 })
	// 只取前 3 个元素就立刻取消！
	count := 0
	for range OrDone(cancelDone, stage) {
		count++
		if count == 3 {
			close(cancelDone)
			break
		}
	}

	// 等待极短时间让所有已取消的协程退出，核实 Goroutine 数量回落到基线
	waitForGoroutinesToSettle(t, baseGoroutines, 500*time.Millisecond)
}

func TestWorkerPool_ConcurrencyLimitAndBackpressure(t *testing.T) {
	const (
		maxWorkers = 3
		queueSize  = 2
		totalJobs  = 15
	)

	done := make(chan struct{})
	defer close(done)

	jobs := make(chan Job[int], queueSize)
	var currentActive atomic.Int32
	var peakActive atomic.Int32

	resultsCh := RunWorkerPool(done, jobs, maxWorkers, func(job Job[int]) (int, error) {
		active := currentActive.Add(1)
		defer currentActive.Add(-1)
		recordMax(&peakActive, active)
		// 模拟慢消费，确保触发背压与并发打满
		time.Sleep(25 * time.Millisecond)
		return job.Payload * 2, nil
	})

	// 观测生产者投递全部 15 个任务的耗时：
	// 若无背压（无限缓冲），推 15 个整数只需几微秒；
	// 因为有界 queueSize=2 且 maxWorkers=3、每任务 25ms，生产者必须被迫阻塞减速！
	produceDone := make(chan time.Duration, 1)
	go func() {
		defer close(jobs)
		start := time.Now()
		for i := 1; i <= totalJobs; i++ {
			jobs <- Job[int]{ID: i, Payload: i}
		}
		produceDone <- time.Since(start)
	}()

	var count int
	for res := range resultsCh {
		if res.Err != nil {
			t.Fatalf("unexpected error on job %d: %v", res.JobID, res.Err)
		}
		if res.Value != res.JobID*2 {
			t.Fatalf("job %d: expected %d, got %d", res.JobID, res.JobID*2, res.Value)
		}
		count++
	}

	if count != totalJobs {
		t.Fatalf("expected %d results, got %d", totalJobs, count)
	}
	if peak := peakActive.Load(); peak > maxWorkers {
		t.Fatalf("concurrency limit violated! peak=%d > maxWorkers=%d", peak, maxWorkers)
	}
	if peak := peakActive.Load(); peak < 2 {
		t.Fatalf("expected pool to run concurrently, but peak=%d", peak)
	}

	produceDur := <-produceDone
	// 至少要等前几批任务被消费腾出队列，生产者耗时必然显著大于 40ms（证明背压生效！）
	if produceDur < 40*time.Millisecond {
		t.Fatalf("expected backpressure to slow down producer, but it finished in %v", produceDur)
	}
}

func TestWorkerPool_ErrorAggregationAndPanicIsolation(t *testing.T) {
	done := make(chan struct{})
	defer close(done)

	payloads := []int{1, 2, 3, 4, 5, 6}
	errSimulated := errors.New("business validation failed")

	summary := ExecuteBatch(done, payloads, 3, 2, func(job Job[int]) (int, error) {
		switch job.Payload {
		case 2:
			return 0, errSimulated
		case 5:
			panic("unexpected divide by zero")
		default:
			return job.Payload * 10, nil
		}
	})

	if len(summary.Results) != 6 {
		t.Fatalf("expected 6 results, got %d", len(summary.Results))
	}
	if summary.SuccessCount != 4 || summary.FailureCount != 2 {
		t.Fatalf("expected 4 successes & 2 failures, got success=%d failure=%d",
			summary.SuccessCount, summary.FailureCount)
	}
	if !errors.Is(summary.Results[1].Err, errSimulated) {
		t.Fatalf("expected job #2 to hold errSimulated, got %v", summary.Results[1].Err)
	}
	if summary.Results[4].Err == nil || !strings.Contains(summary.Results[4].Err.Error(), "panicked") {
		t.Fatalf("expected job #5 panic to be isolated as error, got %v", summary.Results[4].Err)
	}
	if summary.Results[5].Value != 60 || summary.Results[5].Err != nil {
		t.Fatalf("expected healthy job #6 to succeed with 60, got %+v", summary.Results[5])
	}
}

func TestWorkerPool_EarlyCancelNoGoroutineLeak(t *testing.T) {
	// 先确保测试基线稳定
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	done := make(chan struct{})
	jobs := make(chan Job[int], 4)

	resultsCh := RunWorkerPool(done, jobs, 5, func(job Job[int]) (int, error) {
		time.Sleep(15 * time.Millisecond)
		return job.Payload, nil
	})

	// 上游准备投递 1000 个任务，但在 cancel 时必须能立即退出
	go func() {
		defer close(jobs)
		for i := 1; i <= 1000; i++ {
			select {
			case <-done:
				return
			case jobs <- Job[int]{ID: i, Payload: i}:
			}
		}
	}()

	// 消费者只收 2 条结果后就立刻决定取消整个批次，并且不再继续消费 resultsCh！
	received := 0
	for range resultsCh {
		received++
		if received == 2 {
			close(done)
			break
		}
	}

	// 验证所有生产者、5 个 Worker 与关闭协调协程全部安全退出，无任何 Goroutine 泄漏！
	waitForGoroutinesToSettle(t, baseGoroutines, 1*time.Second)
}

func waitForGoroutinesToSettle(t *testing.T, baseline int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		// 允许 ±1 个运行时后台波动，严格来说应该 <= baseline
		if runtime.NumGoroutine() <= baseline {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("potential goroutine leak detected: baseline=%d, current=%d", baseline, runtime.NumGoroutine())
}
