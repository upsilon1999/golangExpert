package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

// DemoUnsafeCounter 故意演示无锁并发执行普通 `count++` 时，多核 CPU 缓存导致的“1+1=1 幽灵丢计数”现象。
// 注意：本函数故意包含 Data Race，仅用于 `go run .` 直观教学观察，切勿在正常 `-race` 单测中调用！
func DemoUnsafeCounter(goroutines, perGoroutine int) int64 {
	var count int64
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perGoroutine; j++ {
				count++ // 💥 非原子三步指令（LOAD -> ADD -> STORE），多核并发必然互相覆盖丢失更新！
			}
		}()
	}
	wg.Wait()
	return count
}

// DemoAtomicCounter 演示使用 sync/atomic.Int64 在多协程高并发累加下实现零竞态、精确无丢失计数。
func DemoAtomicCounter(goroutines, perGoroutine int) int64 {
	var counter atomic.Int64
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perGoroutine; j++ {
				counter.Add(1)
			}
		}()
	}
	wg.Wait()
	return counter.Load()
}

// DemoOnceLoader 演示 Go 1.21+ sync.OnceValue：
// 即使成百上千个 Goroutine 同时调用，底层重型初始化逻辑也严格只执行 1 次，且所有调用者都能拿到完整结果。
func DemoOnceLoader(callers int) (initExecCount int64, results []string) {
	var execCount atomic.Int64

	loadHeavyConfig := sync.OnceValue(func() string {
		execCount.Add(1)
		time.Sleep(15 * time.Millisecond) // 模拟读取磁盘/远端配置耗时
		return "prod-config-v1"
	})

	results = make([]string, callers)
	var wg sync.WaitGroup
	wg.Add(callers)

	for i := 0; i < callers; i++ {
		idx := i
		go func() {
			defer wg.Done()
			results[idx] = loadHeavyConfig()
		}()
	}
	wg.Wait()
	return execCount.Load(), results
}

// DemoSyncPool 演示 sync.Pool 复用临时 bytes.Buffer，同时严格遵守“归还前必须 Reset() 且限制容量上限”铁律。
func DemoSyncPool(workers int) []string {
	pool := &sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}

	out := make([]string, workers)
	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		id := i + 1
		go func() {
			defer wg.Done()
			buf := pool.Get().(*bytes.Buffer)
			// 关键防线：无论正常还是异常返回，归还池前必须 Reset()，防止跨请求脏数据泄露！
			defer func() {
				if buf.Cap() <= 64*1024 {
					buf.Reset()
					pool.Put(buf)
				}
			}()

			buf.WriteString(fmt.Sprintf("user-%02d", id))
			// buf.String() 会生成独立字符串副本，后续 Reset 不会影响返回值
			out[id-1] = buf.String()
		}()
	}

	wg.Wait()
	return out
}

var ErrDownstreamFailed = errors.New("downstream RPC failed")

// DemoErrGroupFailFast 演示 golang.org/x/sync/errgroup：
// 启动多个带并发上限 (SetLimit) 的并发任务；当其中一个返回错误时，
// gCtx 立刻取消，其余正在执行的同伴任务感知到 <-gCtx.Done() 后立即中止止损。
func DemoErrGroupFailFast(ctx context.Context, taskCount, failTaskID int) (canceledSiblings int64, err error) {
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(4) // 限制最大并发度为 4

	var canceled atomic.Int64

	for i := 1; i <= taskCount; i++ {
		taskID := i
		g.Go(func() error {
			if taskID == failTaskID {
				time.Sleep(20 * time.Millisecond)
				return fmt.Errorf("task #%d: %w", taskID, ErrDownstreamFailed)
			}

			// 模拟其他任务较慢，若中途收到同伴报错引发的 gCtx 取消，立刻退出止损！
			if err := SleepWithContext(gCtx, 300*time.Millisecond); err != nil {
				canceled.Add(1)
				return err
			}
			return nil
		})
	}

	err = g.Wait()
	return canceled.Load(), err
}
