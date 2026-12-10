package resilience

import (
	"context"
	"math"
	"math/rand/v2"
	"time"
)

// BackoffWithJitter 计算带 Full Jitter（全随机抖动）的指数退避时长，避免所有消费者在同一毫秒撞击下游引发重试风暴。
func BackoffWithJitter(attempt int, base, maxDelay time.Duration) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if base <= 0 {
		base = 50 * time.Millisecond
	}
	if maxDelay <= 0 {
		maxDelay = 5 * time.Second
	}
	exp := float64(base) * math.Pow(2, float64(attempt))
	capDelay := time.Duration(math.Min(exp, float64(maxDelay)))
	if capDelay <= 1 {
		return capDelay
	}
	return time.Duration(rand.Int64N(int64(capDelay))) + base/4
}

// RetryWithBackoff 执行带 Context 取消感知与指数退避的幂等重试。
// isRetryable 返回 false 时立即终止重试（例如业务错误“库存不足”或参数错误绝不重试）。
func RetryWithBackoff(
	ctx context.Context,
	maxAttempts int,
	baseDelay, maxDelay time.Duration,
	isRetryable func(error) bool,
	fn func(attempt int) error,
) error {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		lastErr = fn(attempt)
		if lastErr == nil {
			return nil
		}
		if isRetryable != nil && !isRetryable(lastErr) {
			return lastErr
		}
		if attempt == maxAttempts-1 {
			break
		}
		sleepDur := BackoffWithJitter(attempt, baseDelay, maxDelay)
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}
