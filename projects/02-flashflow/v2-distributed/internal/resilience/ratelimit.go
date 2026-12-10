package resilience

import (
	"golang.org/x/time/rate"
)

// TokenBucketLimiter 封装 golang.org/x/time/rate 令牌桶限流器，保护 order-api 入口不被无限流量冲垮。
type TokenBucketLimiter struct {
	limiter *rate.Limiter
}

// NewTokenBucketLimiter 构造令牌桶限流器（rps: 每秒补充令牌速率；burst: 允许瞬时突发容量）。
func NewTokenBucketLimiter(rps float64, burst int) *TokenBucketLimiter {
	if rps <= 0 {
		rps = 1000
	}
	if burst <= 0 {
		burst = 100
	}
	return &TokenBucketLimiter{
		limiter: rate.NewLimiter(rate.Limit(rps), burst),
	}
}

// Allow 非阻塞快速判定是否放行当前请求（秒杀入口绝不阻塞等待，超限立即返回 429 快速失败）。
func (l *TokenBucketLimiter) Allow() bool {
	if l == nil || l.limiter == nil {
		return true
	}
	return l.limiter.Allow()
}
