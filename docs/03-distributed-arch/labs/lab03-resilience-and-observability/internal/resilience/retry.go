package resilience

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"time"
)

// PermanentError 标记不可重试的永久性错误（如 400 参数非法、401 未登录、404 资源不存在、库存不足）。
type PermanentError struct {
	Err error
}

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent 将错误包装为永久错误，通知重试器立即停止重试。
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// RetryConfig 指数退避 + Full Jitter 重试配置。
type RetryConfig struct {
	MaxAttempts int           // 总尝试次数（含首次调用），例如 4 表示首次 + 最多 3 次重试
	BaseDelay   time.Duration // 初始退避基准，例如 50ms
	MaxDelay    time.Duration // 退避上限封顶，防止等待变成几分钟
	// IsRetryable 显式决定某错误是否允许重试；默认除 PermanentError 和 Context 取消外才可重试。
	IsRetryable func(err error) bool
	// RandomFloat64 允许单测注入可控随机数，生产默认使用 math/rand/v2 线程安全随机源。
	RandomFloat64 func() float64
}

// ComputeFullJitterDelay 计算 AWS 推荐的 Full Jitter 退避时长：
// sleep = random_between(0, min(MaxDelay, BaseDelay * 2^(attempt-1)))
// 为什么必须加 Jitter？避免 1000 个同时失败的客户端在完全相同的毫秒齐刷刷重砸下游引发“重试风暴”。
func ComputeFullJitterDelay(attempt int, baseDelay, maxDelay time.Duration, randFloat func() float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if baseDelay <= 0 {
		baseDelay = 50 * time.Millisecond
	}
	if maxDelay < baseDelay {
		maxDelay = baseDelay
	}
	if randFloat == nil {
		randFloat = rand.Float64
	}

	// 使用 float64 防止大 attempt 导致位移整数溢出
	exp := math.Pow(2, float64(attempt-1))
	capDelay := time.Duration(float64(baseDelay) * exp)
	if capDelay <= 0 || capDelay > maxDelay {
		capDelay = maxDelay
	}

	r := randFloat()
	if r < 0 {
		r = 0
	}
	if r > 1 {
		r = 1
	}
	return time.Duration(float64(capDelay) * r)
}

// RetryWithJitter 执行带 Full Jitter 指数退避与 Context 取消感知的安全重试。
// 生产红线：
//  1. 只对幂等操作（GET、带 Idempotency-Key 的写操作）开启重试；
//  2. 等待期间使用 time.NewTimer + select 监听 ctx.Done()，绝不用 time.Sleep 卡死超时取消。
func RetryWithJitter(ctx context.Context, cfg RetryConfig, fn func(ctx context.Context, attempt int) error) error {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = 50 * time.Millisecond
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = 2 * time.Second
	}
	if cfg.IsRetryable == nil {
		cfg.IsRetryable = defaultIsRetryable
	}

	var lastErr error
	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		lastErr = err

		// 达到最大次数或遇到不可重试错误（如 4xx / 业务校验失败），立即停止
		if attempt == cfg.MaxAttempts || !cfg.IsRetryable(err) {
			return lastErr
		}

		delay := ComputeFullJitterDelay(attempt, cfg.BaseDelay, cfg.MaxDelay, cfg.RandomFloat64)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			// 必须 Stop 防止短命 timer 残留，且不覆盖上游取消原因
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func defaultIsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var perm *PermanentError
	if errors.As(err, &perm) {
		return false
	}
	return true
}
