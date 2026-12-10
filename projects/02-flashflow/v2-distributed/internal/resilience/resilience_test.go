package resilience

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTokenBucketLimiter(t *testing.T) {
	lim := NewTokenBucketLimiter(1, 2)
	if !lim.Allow() || !lim.Allow() {
		t.Fatal("first 2 burst requests should be allowed")
	}
	if lim.Allow() {
		t.Fatal("3rd immediate request should be rejected")
	}
}

func TestCircuitBreakerStateTransitions(t *testing.T) {
	now := time.Now()
	cb := NewCircuitBreaker(2, 5*time.Second)
	cb.now = func() time.Time { return now }

	if cb.State() != StateClosed {
		t.Fatalf("expected closed, got %v", cb.State())
	}

	boom := errors.New("downstream down")
	_ = cb.Execute(func() error { return boom })
	_ = cb.Execute(func() error { return boom })

	if cb.State() != StateOpen {
		t.Fatalf("expected open after 2 consecutive failures, got %v", cb.State())
	}
	if err := cb.Execute(func() error { return nil }); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen while open, got %v", err)
	}

	// 超过冷却期进入半开态
	now = now.Add(6 * time.Second)
	if cb.State() != StateHalfOpen {
		t.Fatalf("expected half-open after timeout, got %v", cb.State())
	}

	// 半开探测成功 -> 恢复 Closed
	if err := cb.Execute(func() error { return nil }); err != nil {
		t.Fatalf("half-open probe failed: %v", err)
	}
	if cb.State() != StateClosed {
		t.Fatalf("expected closed after successful probe, got %v", cb.State())
	}
}

func TestRetryWithBackoff(t *testing.T) {
	errRetryable := errors.New("transient")
	errFatal := errors.New("bad request")

	attempts := 0
	err := RetryWithBackoff(context.Background(), 3, 5*time.Millisecond, 20*time.Millisecond,
		func(e error) bool { return errors.Is(e, errRetryable) },
		func(attempt int) error {
			attempts++
			if attempt < 2 {
				return errRetryable
			}
			return nil
		},
	)
	if err != nil || attempts != 3 {
		t.Fatalf("expected success on 3rd attempt, err=%v attempts=%d", err, attempts)
	}

	// 不可重试错误必须立即终止
	fatalAttempts := 0
	err = RetryWithBackoff(context.Background(), 5, 5*time.Millisecond, 20*time.Millisecond,
		func(e error) bool { return errors.Is(e, errRetryable) },
		func(int) error {
			fatalAttempts++
			return errFatal
		},
	)
	if !errors.Is(err, errFatal) || fatalAttempts != 1 {
		t.Fatalf("expected immediate stop on non-retryable error, err=%v attempts=%d", err, fatalAttempts)
	}
}
