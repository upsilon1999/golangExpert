package lab01goroutine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"
)

// ErrRequestTimeout 表示下游查询超过上游约定的截止时间。
var ErrRequestTimeout = errors.New("downstream rpc timeout")

// Summary 记录 Lab 1 的对比量化结果。
type Summary struct {
	Requests       int
	TimeoutErrors  int
	BeforeGoroutines int
	AfterGoroutines  int
	LeakedDelta    int
}

// FetchBuggy 复现线上最高发的 Goroutine 泄漏反模式：
// 1. 使用无缓冲 channel 接收子协程结果；
// 2. 子协程没有监听 ctx.Done()，且模拟了一个慢下游；
// 3. 调用方因超时提前返回后，再也无人读取 ch，子协程永久卡死在 `ch <- res` 处！
//
// releaseCh 仅用于测试结束后让实验进程优雅清理泄漏协程，避免影响后续实验统计；
// 在真实线上没有这个逃生阀，这些协程会一直存活直到进程 OOMKill (Exit 137)。
func FetchBuggy(ctx context.Context, downstreamDelay time.Duration, releaseCh <-chan struct{}) (string, error) {
	ch := make(chan string) // ❌ 致命坑 1：无缓冲通道，接收者走后发送者必永久阻塞

	go func() {
		// ❌ 致命坑 2：无视 ctx.Done()，使用裸 time.Sleep 模拟慢下游
		time.Sleep(downstreamDelay)
		select {
		case ch <- "ok":
		case <-releaseCh:
			// 仅为了让实验结束时能够回收演示协程，真实线上不会有这个分支
		}
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", fmt.Errorf("%w: %v", ErrRequestTimeout, ctx.Err())
	}
}

// FetchFixed 演示生产级零泄漏写法：
// 1. 结果通道设为缓冲容量 1（即使接收方已走，发送方也能立即投递并退出）；
// 2. 子协程内用 time.NewTimer + select 监听 ctx.Done()，一旦上游超时立刻止损撤退；
// 3. 记得 stop timer 避免短暂定时器残留。
func FetchFixed(ctx context.Context, downstreamDelay time.Duration) (string, error) {
	ch := make(chan string, 1) // ✅ 容量 1 的缓冲通道：保底绝不阻塞

	go func() {
		timer := time.NewTimer(downstreamDelay)
		defer timer.Stop()

		select {
		case <-timer.C:
			// 无论调用方是否已经超时离开，因为缓冲容量为 1，发送立刻完成，协程安全退出
			ch <- "ok"
		case <-ctx.Done():
			// ✅ 上游取消后直接止损退出，不再空跑下游逻辑
			return
		}
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", fmt.Errorf("%w: %v", ErrRequestTimeout, ctx.Err())
	}
}

// RunComparison 量化对比泄漏版与修复版的 Goroutine 数量变化。
func RunComparison(requests int, reqTimeout, downstreamDelay time.Duration) (buggy Summary, fixed Summary) {
	// 1. 复现泄漏版
	runtime.GC()
	time.Sleep(15 * time.Millisecond)
	releaseCh := make(chan struct{})
	beforeBuggy := runtime.NumGoroutine()

	buggyTimeouts := 0
	for i := 0; i < requests; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), reqTimeout)
		_, err := FetchBuggy(ctx, downstreamDelay, releaseCh)
		cancel()
		if errors.Is(err, ErrRequestTimeout) {
			buggyTimeouts++
		}
	}

	// 等待子协程全部走到 ch <- "ok" 并卡死
	time.Sleep(downstreamDelay + 25*time.Millisecond)
	runtime.GC()
	afterBuggy := runtime.NumGoroutine()

	buggy = Summary{
		Requests:         requests,
		TimeoutErrors:    buggyTimeouts,
		BeforeGoroutines: beforeBuggy,
		AfterGoroutines:  afterBuggy,
		LeakedDelta:      afterBuggy - beforeBuggy,
	}

	// 释放演示用卡死协程，给修复版干净基线
	close(releaseCh)
	time.Sleep(25 * time.Millisecond)
	runtime.GC()

	// 2. 验证修复版
	beforeFixed := runtime.NumGoroutine()
	fixedTimeouts := 0
	for i := 0; i < requests; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), reqTimeout)
		_, err := FetchFixed(ctx, downstreamDelay)
		cancel()
		if errors.Is(err, ErrRequestTimeout) {
			fixedTimeouts++
		}
	}

	time.Sleep(downstreamDelay + 25*time.Millisecond)
	runtime.GC()
	afterFixed := runtime.NumGoroutine()

	fixed = Summary{
		Requests:         requests,
		TimeoutErrors:    fixedTimeouts,
		BeforeGoroutines: beforeFixed,
		AfterGoroutines:  afterFixed,
		LeakedDelta:      afterFixed - beforeFixed,
	}

	return buggy, fixed
}
