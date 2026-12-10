package resilience

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalTokenBucket_AllowBurstAndIsolateKeys(t *testing.T) {
	t.Parallel()

	// 每秒补 1 个，桶容量 3：同一 key 瞬间最多放行 3 次，第 4 次必被拒绝
	tb := NewLocalTokenBucket(1, 3, time.Minute)

	for i := 0; i < 3; i++ {
		if !tb.Allow("user-A") {
			t.Fatalf("expected request %d for user-A to be allowed", i+1)
		}
	}
	if tb.Allow("user-A") {
		t.Fatalf("expected 4th burst request for user-A to be rejected")
	}
	// 不同 key 配额隔离，user-B 应仍可正常放行
	if !tb.Allow("user-B") {
		t.Fatalf("expected user-B to have independent quota")
	}
	// 验证清理过期 key 机制，防内存泄漏
	removed := tb.CleanupExpired(time.Now().Add(2 * time.Minute))
	if removed != 2 {
		t.Fatalf("expected 2 expired limiters cleaned, got %d", removed)
	}
}

func TestCircuitBreaker_StateTransitions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var transitions []string

	cb := NewCircuitBreaker(BreakerConfig{
		Name:             "inventory-rpc",
		MinRequests:      4,
		FailureRatio:     0.5,
		OpenTimeout:      10 * time.Second,
		HalfOpenMaxProbe: 2,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		OnStateChange: func(_ string, from, to BreakerState) {
			transitions = append(transitions, from.String()+"->"+to.String())
		},
	})

	downErr := errors.New("upstream 503")
	// 1. 闭合态：2 成功 + 2 失败 -> 失败率 50% 达阈值且满足 MinRequests=4，触发跳闸 OPEN
	_ = cb.Execute(func() error { return nil })
	_ = cb.Execute(func() error { return nil })
	_ = cb.Execute(func() error { return downErr })
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED before MinRequests reached, got %s", cb.State())
	}
	_ = cb.Execute(func() error { return downErr })
	if cb.State() != StateOpen {
		t.Fatalf("expected OPEN after 50%% failure ratio, got %s", cb.State())
	}

	// 2. 断开态：直接快速拒绝，不再调用真实下游 fn
	called := false
	err := cb.Execute(func() error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen, got %v", err)
	}
	if called {
		t.Fatalf("downstream fn should NOT be called while circuit is OPEN")
	}

	// 3. 冷却期到期：自动切入 HALF-OPEN，先测试探针失败立刻重回 OPEN
	mu.Lock()
	now = now.Add(11 * time.Second)
	mu.Unlock()
	if cb.State() != StateHalfOpen {
		t.Fatalf("expected HALF-OPEN after OpenTimeout, got %s", cb.State())
	}
	_ = cb.Execute(func() error { return downErr })
	if cb.State() != StateOpen {
		t.Fatalf("expected immediate fallback to OPEN when probe fails, got %s", cb.State())
	}

	// 4. 再次冷却结束：连续 2 个探针成功 -> 恢复 CLOSED
	mu.Lock()
	now = now.Add(11 * time.Second)
	mu.Unlock()
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("probe 1 failed: %v", err)
	}
	if cb.State() != StateHalfOpen {
		t.Fatalf("expected still HALF-OPEN after 1/2 probes, got %s", cb.State())
	}
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("probe 2 failed: %v", err)
	}
	if cb.State() != StateClosed {
		t.Fatalf("expected CLOSED after 2/2 successful probes, got %s", cb.State())
	}

	want := []string{
		"CLOSED->OPEN",
		"OPEN->HALF-OPEN",
		"HALF-OPEN->OPEN",
		"OPEN->HALF-OPEN",
		"HALF-OPEN->CLOSED",
	}
	if len(transitions) != len(want) {
		t.Fatalf("unexpected transitions: got %v, want %v", transitions, want)
	}
	for i := range want {
		if transitions[i] != want[i] {
			t.Fatalf("transition[%d]: got %s, want %s", i, transitions[i], want[i])
		}
	}
}

func TestSafeSingleflight_CoalescesAndIsolatesFirstCallerCancel(t *testing.T) {
	t.Parallel()

	sf := NewSafeSingleflight[string](2 * time.Second)

	var dbCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	loader := func(loadCtx context.Context) (string, error) {
		dbCalls.Add(1)
		close(started)
		select {
		case <-loadCtx.Done():
			return "", loadCtx.Err()
		case <-release:
			return "SKU-GPU-4090:$1999", nil
		}
	}

	// 协程 1（首请求）在回源开始后立刻模拟用户关闭网页取消 ctx
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	var wg sync.WaitGroup
	var err1 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, err1 = sf.Do(ctx1, "product:4090", loader)
	}()

	<-started

	// 同时涌入 20 个正常用户请求相同热点 key
	const followers = 20
	results := make([]string, followers)
	errs := make([]error, followers)
	for i := 0; i < followers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			val, _, err := sf.Do(context.Background(), "product:4090", loader)
			results[idx] = val
			errs[idx] = err
		}(i)
	}

	// 等 follower 都进入等待后再取消首请求
	time.Sleep(25 * time.Millisecond)
	cancel1()
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	// 验证 1：21 个并发请求只触发了 1 次真正回源
	if got := dbCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 backend call, got %d", got)
	}
	// 验证 2：首请求自己体面退出返回 context.Canceled
	if !errors.Is(err1, context.Canceled) {
		t.Fatalf("expected first caller to get context.Canceled, got %v", err1)
	}
	// 验证 3：其余 20 个正常用户未受连坐，全部成功拿到结果！
	for i := 0; i < followers; i++ {
		if errs[i] != nil {
			t.Fatalf("follower %d unexpectedly failed: %v", i, errs[i])
		}
		if results[i] != "SKU-GPU-4090:$1999" {
			t.Fatalf("follower %d unexpected result: %q", i, results[i])
		}
	}
}

func TestRetryWithJitter_StopsOnPermanentAndRespectsContext(t *testing.T) {
	t.Parallel()

	t.Run("transient error succeeds on 3rd attempt", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		err := RetryWithJitter(context.Background(), RetryConfig{
			MaxAttempts:   4,
			BaseDelay:     5 * time.Millisecond,
			MaxDelay:      50 * time.Millisecond,
			RandomFloat64: func() float64 { return 0.5 },
		}, func(_ context.Context, attempt int) error {
			attempts = attempt
			if attempt < 3 {
				return errors.New("temporary 503")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("expected success on 3rd attempt, got %v", err)
		}
		if attempts != 3 {
			t.Fatalf("expected 3 attempts, got %d", attempts)
		}
	})

	t.Run("permanent 400 error never retries", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		err := RetryWithJitter(context.Background(), RetryConfig{
			MaxAttempts: 5,
			BaseDelay:   5 * time.Millisecond,
		}, func(_ context.Context, attempt int) error {
			attempts = attempt
			return Permanent(errors.New("400 bad request"))
		})
		if err == nil {
			t.Fatalf("expected error, got nil")
		}
		if attempts != 1 {
			t.Fatalf("permanent error must stop immediately at attempt 1, got %d", attempts)
		}
	})

	t.Run("canceling context interrupts backoff wait immediately", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := RetryWithJitter(ctx, RetryConfig{
			MaxAttempts:   5,
			BaseDelay:     5 * time.Second, // 故意给超大等待，验证会被 ctx 秒断
			MaxDelay:      10 * time.Second,
			RandomFloat64: func() float64 { return 1.0 },
		}, func(_ context.Context, _ int) error {
			return errors.New("transient timeout")
		})
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
		if elapsed > 300*time.Millisecond {
			t.Fatalf("retry wait ignored context cancellation, elapsed=%v", elapsed)
		}
	})
}

type stubProductDeps struct {
	baseDelay time.Duration
	invDelay  time.Duration
	recDelay  time.Duration
	baseErr   error
	recErr    error
}

func (s stubProductDeps) FetchBaseInfo(ctx context.Context, _ string) (string, int64, error) {
	if err := sleepCtx(ctx, s.baseDelay); err != nil {
		return "", 0, err
	}
	if s.baseErr != nil {
		return "", 0, s.baseErr
	}
	return "Mechanical Keyboard Pro", 79900, nil
}

func (s stubProductDeps) FetchInventory(ctx context.Context, _ string) (int, error) {
	if err := sleepCtx(ctx, s.invDelay); err != nil {
		return 0, err
	}
	return 42, nil
}

func (s stubProductDeps) FetchRecommendations(ctx context.Context, _ string) ([]string, error) {
	if err := sleepCtx(ctx, s.recDelay); err != nil {
		return nil, err
	}
	if s.recErr != nil {
		return nil, s.recErr
	}
	return []string{"SKU-MOUSE-01", "SKU-PAD-02"}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func TestFetchProductDetailFanout_FasterThanSerialAndDegradesWeakDep(t *testing.T) {
	t.Parallel()

	deps := stubProductDeps{
		baseDelay: 60 * time.Millisecond,
		invDelay:  50 * time.Millisecond,
		recDelay:  70 * time.Millisecond,
	}

	startSerial := time.Now()
	_, err := FetchProductDetailSerial(context.Background(), deps, "SKU-KB-01")
	if err != nil {
		t.Fatalf("serial failed: %v", err)
	}
	serialDur := time.Since(startSerial)

	startFanout := time.Now()
	detail, err := FetchProductDetailFanout(context.Background(), deps, "SKU-KB-01", 3)
	if err != nil {
		t.Fatalf("fanout failed: %v", err)
	}
	fanoutDur := time.Since(startFanout)

	if fanoutDur >= serialDur {
		t.Fatalf("expected fanout (%v) to be noticeably faster than serial (%v)", fanoutDur, serialDur)
	}
	if detail.Stock != 42 || len(detail.Recommendations) != 2 {
		t.Fatalf("unexpected fanout detail: %+v", detail)
	}

	// 验证弱依赖推荐服务挂掉时优雅降级，不影响主详情返回
	degradedDeps := stubProductDeps{
		baseDelay: 10 * time.Millisecond,
		invDelay:  10 * time.Millisecond,
		recDelay:  10 * time.Millisecond,
		recErr:    errors.New("recs service down"),
	}
	degradedDetail, err := FetchProductDetailFanout(context.Background(), degradedDeps, "SKU-KB-01", 3)
	if err != nil {
		t.Fatalf("weak dependency failure should NOT fail overall request, got %v", err)
	}
	if !degradedDetail.DegradedRecs || degradedDetail.Recommendations == nil || len(degradedDetail.Recommendations) != 0 {
		t.Fatalf("expected graceful empty slice degradation, got %+v", degradedDetail)
	}
}

func TestLocalTokenBucket_WaitRespectsContext(t *testing.T) {
	t.Parallel()

	// 极慢速率（每 10 秒 1 个，突发 1），第 1 次耗尽后第 2 次 Wait 应被短超时立刻取消
	tb := NewLocalTokenBucket(0.1, 1, time.Minute)
	if !tb.Allow("batch-job") {
		t.Fatalf("first burst token should be allowed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := tb.Wait(ctx, "batch-job"); err == nil {
		t.Fatalf("expected Wait to fail when context times out")
	}
}

func TestRetryWrappingCircuitBreaker_StopsImmediatelyOnCircuitOpen(t *testing.T) {
	t.Parallel()

	// 验证 04a 3.7 节“黄金防线嵌套顺序”：外层 Retry 遇到内层熔断器跳闸（ErrCircuitOpen）应立即停止重试，避免空撞墙
	cb := NewCircuitBreaker(BreakerConfig{
		Name:         "payment-rpc",
		MinRequests:  2,
		FailureRatio: 0.5,
		OpenTimeout:  time.Minute,
	})

	var backendHits int
	err := RetryWithJitter(context.Background(), RetryConfig{
		MaxAttempts:   5,
		BaseDelay:     1 * time.Millisecond,
		MaxDelay:      5 * time.Millisecond,
		RandomFloat64: func() float64 { return 0.5 },
		IsRetryable: func(err error) bool {
			// 关键规则：一旦熔断器已断开，不再盲目重试！
			return !errors.Is(err, ErrCircuitOpen)
		},
	}, func(_ context.Context, _ int) error {
		return cb.Execute(func() error {
			backendHits++
			return errors.New("503 upstream overloaded")
		})
	})

	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected retry loop to stop with ErrCircuitOpen, got %v", err)
	}
	// MinRequests=2，前 2 次失败后跳闸，第 3 次尝试被熔断器微秒级拦截并返回 ErrCircuitOpen，因此真实打到下游仅 2 次而非 5 次！
	if backendHits != 2 {
		t.Fatalf("expected exactly 2 backend hits before circuit breaker halted retries, got %d", backendHits)
	}
}
