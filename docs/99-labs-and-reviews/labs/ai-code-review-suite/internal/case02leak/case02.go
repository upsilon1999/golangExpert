package case02leak

import (
	"context"
	"errors"
	"runtime"
	"time"
)

var ErrTimeout = errors.New("upstream timeout")

// BuggyFetchWithTimeout 还原 AI 生成的经典超时封装：
// 使用无缓冲 channel，当调用方因超时先行退出后，子协程在 ch <- result 处永久阻塞泄漏。
func BuggyFetchWithTimeout(ctx context.Context, upstreamDelay time.Duration) (string, error) {
	ch := make(chan string) // ❌ 坑 1：无缓冲通道，接收方超时离开后发送方永远卡死
	go func() {
		// ❌ 坑 2：既没把 ctx 传给下游，也没用 select 监听 ctx.Done()
		time.Sleep(upstreamDelay)
		ch <- "payload"
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", ErrTimeout
	}
}

// FixedFetchWithTimeout 生产级修复：
// 1. 缓冲容量 1，确保即便调用方刚刚超时离开，发送方也能无阻塞写完并退出；
// 2. 下游模拟等待监听 ctx.Done()（用 time.NewTimer + Stop 代替 time.After/Sleep），提前撤退零浪费。
func FixedFetchWithTimeout(ctx context.Context, upstreamDelay time.Duration) (string, error) {
	ch := make(chan string, 1) // ✅ 修复 1：容量为 1 的有缓冲通道兜底
	go func() {
		timer := time.NewTimer(upstreamDelay)
		defer timer.Stop() // ✅ 修复 2：杜绝 time.After 在高并发循环里堆积未到期 Timer

		select {
		case <-timer.C:
			select {
			case ch <- "payload":
			case <-ctx.Done():
			}
		case <-ctx.Done():
			return
		}
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", ErrTimeout
	}
}

// BuggyLoopWithTimeAfter 演示高频循环里每轮调用 time.After 产生的多余定时器分配。
func BuggyLoopWithTimeAfter(in <-chan int, idleTimeout time.Duration) int {
	count := 0
	for {
		select {
		case _, ok := <-in:
			if !ok {
				return count
			}
			count++
		case <-time.After(idleTimeout): // ❌ 坑 3：每次循环都新分配一个 Timer，直到 idleTimeout 才被 GC 释放
			return count
		}
	}
}

// FixedLoopWithReusableTimer 生产级修复：循环外复用单个 Timer + 安全排空 Reset。
func FixedLoopWithReusableTimer(in <-chan int, idleTimeout time.Duration) int {
	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()

	count := 0
	for {
		select {
		case _, ok := <-in:
			if !ok {
				return count
			}
			count++
			// Go 1.23+ timer.Reset 自动安全处理通道排空，无需旧版本手工 drain
			timer.Reset(idleTimeout)
		case <-timer.C:
			return count
		}
	}
}

type Summary struct {
	BuggyLeakedGoroutines int
	FixedLeakedGoroutines int
}

// RunDemo 触发 20 次超时请求，对比 Buggy 与 Fixed 的净泄漏协程数。
func RunDemo() Summary {
	const rounds = 20

	runtime.GC()
	baseBuggy := runtime.NumGoroutine()
	for range rounds {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		_, _ = BuggyFetchWithTimeout(ctx, 15*time.Millisecond)
		cancel()
	}
	// 等待所有慢子协程醒来并卡死在无缓冲 ch <- "payload" 上
	time.Sleep(35 * time.Millisecond)
	buggyDelta := runtime.NumGoroutine() - baseBuggy

	runtime.GC()
	baseFixed := runtime.NumGoroutine()
	for range rounds {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		_, _ = FixedFetchWithTimeout(ctx, 15*time.Millisecond)
		cancel()
	}
	time.Sleep(35 * time.Millisecond)
	fixedDelta := runtime.NumGoroutine() - baseFixed
	if fixedDelta < 0 {
		fixedDelta = 0
	}

	return Summary{
		BuggyLeakedGoroutines: buggyDelta,
		FixedLeakedGoroutines: fixedDelta,
	}
}
