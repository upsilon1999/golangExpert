package limiter

import (
	"context"
	"math"
	"sync"
	"time"
)

// Limiter 是一个纯 Go 标准库实现的并发安全令牌桶限速器（Token Bucket）。
//
// 核心原理（惰性补充 + 预借等待）：
// 1. 不需要单独启动后台 Ticker 协程往桶里放令牌（避免无谓的协程与定时器开销）；
// 2. 每次请求到来时，根据「当前时间 - 上次更新时间」按 rate 精确计算期间应生成的令牌数；
// 3. 若桶内令牌不足 1 个，采用“预借债务”方式计算出本协程需要等待的精确时长后**立刻释放互斥锁**，
//    再在锁外使用 time.NewTimer 配合 ctx.Done() 等待，绝不在持锁期间休眠阻塞其他协程。
type Limiter struct {
	mu      sync.Mutex
	rate    float64   // 每秒补充的令牌数（QPS）；<= 0 表示不限速
	burst   float64   // 桶的最大容量（允许的瞬时突发请求数）
	tokens  float64   // 当前桶内令牌数（预借等待时可短暂为负值）
	last    time.Time // 上次计算令牌补充的时间点
	nowFunc func() time.Time
}

// New 创建一个令牌桶限速器。
// - ratePerSec <= 0 表示不限速，Wait 和 Allow 将直接放行；
// - burst <= 0 时默认设为 1，以在压测场景下实现平滑匀速发包，避免启动瞬间突发打满目标服务。
func New(ratePerSec float64, burst int) *Limiter {
	if ratePerSec <= 0 {
		return &Limiter{rate: 0}
	}
	if burst <= 0 {
		burst = 1
	}
	now := time.Now()
	return &Limiter{
		rate:    ratePerSec,
		burst:   float64(burst),
		tokens:  float64(burst),
		last:    now,
		nowFunc: time.Now,
	}
}

// newWithClock 允许单元测试注入可控时钟，彻底消除依赖真实 time.Sleep 的不稳定测试。
func newWithClock(ratePerSec float64, burst int, clock func() time.Time) *Limiter {
	l := New(ratePerSec, burst)
	if clock != nil {
		l.nowFunc = clock
		l.last = clock()
	}
	return l
}

// Allow 尝试非阻塞地立即获取 1 个令牌；成功返回 true，令牌不足返回 false。
func (l *Limiter) Allow() bool {
	if l == nil || l.rate <= 0 {
		return true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	l.refillLocked(l.nowFunc())
	if l.tokens >= 1.0 {
		l.tokens -= 1.0
		return true
	}
	return false
}

// Wait 阻塞等待直到获得 1 个令牌，或 ctx 被取消/超时。
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil || l.rate <= 0 {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	waitDur := l.reserve()
	if waitDur <= 0 {
		return nil
	}

	// 注意：绝不在循环或高频路径中使用 time.After，因为未到期的底层 Timer 无法被提前回收。
	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		// 协程在等待期间被取消，归还先前预借的 1 个令牌，避免拖慢其他仍在运行的协程。
		l.refund(1.0)
		return ctx.Err()
	}
}

// reserve 在极短的持锁临界区内计算并预扣 1 个令牌，返回调用方在锁外需要等待的时长。
func (l *Limiter) reserve() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.refillLocked(l.nowFunc())
	l.tokens -= 1.0
	if l.tokens >= 0 {
		return 0
	}

	// tokens 为负表示存在令牌缺口，计算补齐该缺口所需的时间。
	deficit := -l.tokens
	waitSeconds := deficit / l.rate
	return time.Duration(math.Ceil(waitSeconds * float64(time.Second)))
}

// refund 将被取消协程预借的令牌归还到桶中（不超过 burst 上限）。
func (l *Limiter) refund(n float64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.refillLocked(l.nowFunc())
	l.tokens += n
	if l.tokens > l.burst {
		l.tokens = l.burst
	}
}

// refillLocked 根据时间差补充令牌；调用前必须已持有 l.mu。
func (l *Limiter) refillLocked(now time.Time) {
	if now.After(l.last) {
		elapsed := now.Sub(l.last).Seconds()
		l.tokens += elapsed * l.rate
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
		l.last = now
	}
}
