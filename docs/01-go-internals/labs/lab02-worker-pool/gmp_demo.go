package main

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// MeasureGoroutineBurst 启动 count 个极轻量 Goroutine，实测全部完成耗时与堆内存变化。
// 用来直观印证 Goroutine 2KB 初始栈与用户态调度的高效性。
func MeasureGoroutineBurst(count int) (elapsed time.Duration, completed int64, heapDeltaKB int64) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	// 零基础注释：普通 `count++` 在多核并发下会发生互相覆盖（数据竞态），
	// 这里先使用标准库 sync/atomic 提供的“并发安全整数计数器”保证统计精确（原理将在下一篇 07 详解）。
	var doneCount atomic.Int64
	var wg sync.WaitGroup
	wg.Add(count)

	start := time.Now()
	for i := 0; i < count; i++ {
		go func() {
			defer wg.Done()
			doneCount.Add(1)
		}()
	}
	wg.Wait()
	elapsed = time.Since(start)

	runtime.ReadMemStats(&after)
	if after.HeapAlloc >= before.HeapAlloc {
		heapDeltaKB = int64((after.HeapAlloc - before.HeapAlloc) / 1024)
	}
	return elapsed, doneCount.Load(), heapDeltaKB
}

// CompareSerialVsConcurrent 对比同一批模拟 IO 耗时任务在串行与多协程并发下的执行时间。
// 证明：在 Go 中单个 Goroutine 休眠/等待网络 IO 时，底层 OS 线程 M 会立刻切换去执行其他 G。
func CompareSerialVsConcurrent(taskCount int, workDelay time.Duration) (serialDur, concurrentDur time.Duration) {
	// 1. 串行执行：总耗时约为 taskCount * workDelay
	serialStart := time.Now()
	for i := 0; i < taskCount; i++ {
		time.Sleep(workDelay)
	}
	serialDur = time.Since(serialStart)

	// 2. 并发执行：总耗时约为 1 * workDelay
	concurrentStart := time.Now()
	var wg sync.WaitGroup
	wg.Add(taskCount)
	for i := 0; i < taskCount; i++ {
		go func() {
			defer wg.Done()
			time.Sleep(workDelay)
		}()
	}
	wg.Wait()
	concurrentDur = time.Since(concurrentStart)
	return serialDur, concurrentDur
}

// CompareCPUBoundSerialVsParallel 对比纯 CPU 密集计算（统计 [2, limit] 内素数个数）在
// “单协程串行”与“按 CPU 核数分片多核并行”下的真实耗时差距，直观印证 Go GMP 多核并行威力。
func CompareCPUBoundSerialVsParallel(limit int, workers int) (serialCount, parallelCount int, serialDur, parallelDur time.Duration) {
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}

	// 1. 单协程串行计算
	serialStart := time.Now()
	serialCount = countPrimesInRange(2, limit)
	serialDur = time.Since(serialStart)

	// 2. 多核并行分片计算（将区间切分为 workers 份，每份由独立 Goroutine 并行算完再汇总）
	parallelStart := time.Now()
	chunkSize := (limit - 1 + workers - 1) / workers
	partialCounts := make(chan int, workers)
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		startNum := 2 + w*chunkSize
		if startNum > limit {
			break
		}
		endNum := startNum + chunkSize - 1
		if endNum > limit {
			endNum = limit
		}
		wg.Add(1)
		go func(from, to int) {
			defer wg.Done()
			partialCounts <- countPrimesInRange(from, to)
		}(startNum, endNum)
	}

	go func() {
		wg.Wait()
		close(partialCounts)
	}()

	for c := range partialCounts {
		parallelCount += c
	}
	parallelDur = time.Since(parallelStart)
	return serialCount, parallelCount, serialDur, parallelDur
}

func countPrimesInRange(from, to int) int {
	if from < 2 {
		from = 2
	}
	count := 0
	for n := from; n <= to; n++ {
		if isPrime(n) {
			count++
		}
	}
	return count
}

func isPrime(n int) bool {
	if n < 2 {
		return false
	}
	if n == 2 {
		return true
	}
	if n%2 == 0 {
		return false
	}
	for i := 3; i*i <= n; i += 2 {
		if n%i == 0 {
			return false
		}
	}
	return true
}

// recordMax 使用并发安全的“比较并交换（CompareAndSwap）”更新历史最大值：
// 若 candidate 大于当前记录的 peak，则以原子方式尝试把 peak 替换成 candidate（详见下一篇 07 原子操作）。
func recordMax(peak *atomic.Int32, candidate int32) {
	for {
		cur := peak.Load()
		if candidate <= cur || peak.CompareAndSwap(cur, candidate) {
			return
		}
	}
}

// SafeGo 生产级安全启动后台协程包装器：
// 必须把 defer recover() 写在子协程内部，才能防止子协程 panic 直接拖垮整个 Go 进程。
func SafeGo(fn func(), onPanic func(r any)) {
	go func() {
		defer func() {
			if r := recover(); r != nil && onPanic != nil {
				onPanic(r)
			}
		}()
		fn()
	}()
}
