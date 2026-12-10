package resilience

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// BreakerState 熔断器三态枚举。
type BreakerState int

const (
	StateClosed   BreakerState = iota // 闭合态：正常放行请求，持续统计失败率
	StateOpen                         // 断开态：直接快速失败（Fail-Fast），保护慢/故障下游
	StateHalfOpen                     // 半开态：冷却期结束，放行极少数探针请求试探下游是否恢复
)

func (s BreakerState) String() string {
	switch s {
	case StateClosed:
		return "CLOSED"
	case StateOpen:
		return "OPEN"
	case StateHalfOpen:
		return "HALF-OPEN"
	default:
		return "UNKNOWN"
	}
}

var (
	// ErrCircuitOpen 表示熔断器处于断开态，请求被直接快速拒绝。
	ErrCircuitOpen = errors.New("circuit breaker is open")
	// ErrHalfOpenTooManyRequests 表示熔断器处于半开态，探针配额已占满，其余请求继续快速拒绝。
	ErrHalfOpenTooManyRequests = errors.New("circuit breaker half-open probe limit reached")
)

// BreakerConfig 熔断器配置。
type BreakerConfig struct {
	Name             string
	MinRequests      uint32        // 触发熔断的最小样本数，防止刚启动 1 次偶发抖动就误熔断
	FailureRatio     float64       // 失败率阈值，例如 0.5 表示失败率 >= 50% 即跳闸
	OpenTimeout      time.Duration // 断开态冷却时间，到期后转入半开态试探
	HalfOpenMaxProbe uint32        // 半开态允许并发/累计通过的探针数，全部成功才切回闭合态
	Now              func() time.Time
	OnStateChange    func(name string, from, to BreakerState)
}

// CircuitBreaker 生产级线程安全三态熔断器（教学与实战精简版，语义对齐 sony/gobreaker）。
type CircuitBreaker struct {
	mu  sync.Mutex
	cfg BreakerConfig

	state         BreakerState
	openedAt      time.Time
	totalReqs     uint32
	failedReqs    uint32
	halfOpenInFly uint32
	halfOpenSucc  uint32
}

// NewCircuitBreaker 构造三态熔断器，自动填充安全默认值。
func NewCircuitBreaker(cfg BreakerConfig) *CircuitBreaker {
	if cfg.Name == "" {
		cfg.Name = "default"
	}
	if cfg.MinRequests == 0 {
		cfg.MinRequests = 5
	}
	if cfg.FailureRatio <= 0 || cfg.FailureRatio > 1 {
		cfg.FailureRatio = 0.5
	}
	if cfg.OpenTimeout <= 0 {
		cfg.OpenTimeout = 10 * time.Second
	}
	if cfg.HalfOpenMaxProbe == 0 {
		cfg.HalfOpenMaxProbe = 2
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &CircuitBreaker{
		cfg:   cfg,
		state: StateClosed,
	}
}

// State 返回当前时刻的熔断器状态（若冷却期已过会自动反映为 StateHalfOpen）。
func (cb *CircuitBreaker) State() BreakerState {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.checkOpenTimeoutLocked(cb.cfg.Now())
	return cb.state
}

// Execute 用熔断器包裹一次下游调用。
// 关键原则：绝不在持锁状态下调用 fn()，避免慢下游锁死整个熔断器的状态检查！
func (cb *CircuitBreaker) Execute(fn func() error) error {
	if err := cb.beforeRequest(); err != nil {
		return err
	}

	// 若业务函数内部发生 panic，按失败记账并继续向外 panic，绝不能让 halfOpenInFly 计数泄漏。
	panicked := true
	var callErr error
	defer func() {
		if panicked {
			cb.afterRequest(errors.New("panic inside circuit breaker"))
		}
	}()

	callErr = fn()
	panicked = false
	cb.afterRequest(callErr)
	return callErr
}

func (cb *CircuitBreaker) beforeRequest() error {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	now := cb.cfg.Now()
	cb.checkOpenTimeoutLocked(now)

	switch cb.state {
	case StateClosed:
		return nil
	case StateOpen:
		return fmt.Errorf("%w: %s", ErrCircuitOpen, cb.cfg.Name)
	case StateHalfOpen:
		// 半开态严格限制探针数量：如果已经放出足够探针，其余并发请求仍直接拒绝，防止瞬间洪峰二次打死刚恢复的下游
		if cb.halfOpenInFly+cb.halfOpenSucc >= cb.cfg.HalfOpenMaxProbe {
			return fmt.Errorf("%w: %s", ErrHalfOpenTooManyRequests, cb.cfg.Name)
		}
		cb.halfOpenInFly++
		return nil
	default:
		return nil
	}
}

func (cb *CircuitBreaker) afterRequest(err error) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	now := cb.cfg.Now()

	switch cb.state {
	case StateClosed:
		cb.totalReqs++
		if err != nil {
			cb.failedReqs++
		}
		if cb.totalReqs >= cb.cfg.MinRequests {
			ratio := float64(cb.failedReqs) / float64(cb.totalReqs)
			if ratio >= cb.cfg.FailureRatio {
				cb.transitionLocked(StateOpen, now)
			}
		}
	case StateHalfOpen:
		if cb.halfOpenInFly > 0 {
			cb.halfOpenInFly--
		}
		if err != nil {
			// 半开态任意探针失败，说明下游还没真恢复，立刻重新跳闸进入下一个冷却期
			cb.transitionLocked(StateOpen, now)
			return
		}
		cb.halfOpenSucc++
		if cb.halfOpenSucc >= cb.cfg.HalfOpenMaxProbe {
			// 连续多个探针全部成功，确认下游健康，切回正常闭合态并重置窗口计数
			cb.transitionLocked(StateClosed, now)
		}
	case StateOpen:
		// 已跳闸，无需额外状态转换
	}
}

func (cb *CircuitBreaker) checkOpenTimeoutLocked(now time.Time) {
	if cb.state == StateOpen && !now.Before(cb.openedAt.Add(cb.cfg.OpenTimeout)) {
		cb.transitionLocked(StateHalfOpen, now)
	}
}

func (cb *CircuitBreaker) transitionLocked(next BreakerState, now time.Time) {
	if cb.state == next {
		return
	}
	prev := cb.state
	cb.state = next
	cb.totalReqs = 0
	cb.failedReqs = 0
	cb.halfOpenInFly = 0
	cb.halfOpenSucc = 0
	if next == StateOpen {
		cb.openedAt = now
	}
	if cb.cfg.OnStateChange != nil {
		// 回调可能打日志或上报指标，复制参数即可；教学示例保持同步调用确保测试可观察顺序
		cb.cfg.OnStateChange(cb.cfg.Name, prev, next)
	}
}
