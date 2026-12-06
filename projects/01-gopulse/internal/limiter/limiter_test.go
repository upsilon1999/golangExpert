package limiter

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiter_AllowDeterministicClock(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newWithClock(10, 3, func() time.Time { return now })

	// 初始桶满，可以连续消费 burst=3 个令牌
	for i := range 3 {
		if !l.Allow() {
			t.Fatalf("expected initial token #%d to be allowed", i+1)
		}
	}
	// 第 4 次立即失败
	if l.Allow() {
		t.Fatal("expected 4th immediate token to be rejected")
	}

	// 前进 100ms（10 QPS -> 刚好补充 1 个令牌）
	now = now.Add(100 * time.Millisecond)
	if !l.Allow() {
		t.Fatal("expected 1 token after 100ms at 10 QPS")
	}
	if l.Allow() {
		t.Fatal("expected bucket to be empty again")
	}

	// 前进 10 秒：令牌数必须封顶在 burst=3，不能无限囤积
	now = now.Add(10 * time.Second)
	for i := range 3 {
		if !l.Allow() {
			t.Fatalf("expected refilled token #%d to be allowed", i+1)
		}
	}
	if l.Allow() {
		t.Fatal("tokens exceeded burst cap")
	}
}

func TestLimiter_UnlimitedWhenRateZero(t *testing.T) {
	l := New(0, 0)
	for range 50 {
		if !l.Allow() {
			t.Fatal("unlimited limiter rejected Allow()")
		}
		if err := l.Wait(context.Background()); err != nil {
			t.Fatalf("unlimited limiter returned error: %v", err)
		}
	}
}

func TestLimiter_WaitPacingAndConcurrency(t *testing.T) {
	// 100 QPS, burst=1：发送 11 个请求至少需要 (11 - 1) / 100 = 100ms
	l := New(100, 1)

	const total = 11
	var (
		wg      sync.WaitGroup
		allowed atomic.Int64
	)

	start := time.Now()
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Wait(context.Background()); err == nil {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	if allowed.Load() != total {
		t.Fatalf("expected %d allowed calls, got %d", total, allowed.Load())
	}
	// 留出少量时钟精度容差（85ms），避免低频 CI 抖动导致误报
	if elapsed < 85*time.Millisecond {
		t.Fatalf("rate limiter paced too fast: elapsed=%v (expected >= ~100ms)", elapsed)
	}
}

func TestLimiter_WaitCancelRefundsToken(t *testing.T) {
	// 1 QPS, burst=1：先消耗掉初始令牌，让后续请求需要等待 1 秒
	l := New(1, 1)
	if !l.Allow() {
		t.Fatal("expected initial token")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := l.Wait(ctx)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("Wait did not abort promptly on context cancel: elapsed=%v", elapsed)
	}

	// 验证退还机制：被取消的请求退还令牌后，桶内欠债应回到 >= 0 附近（不会变成 -1 拖累后续请求）
	l.mu.Lock()
	tokens := l.tokens
	l.mu.Unlock()
	if tokens < -0.05 {
		t.Fatalf("expected refunded tokens >= 0, got %f", tokens)
	}
}
