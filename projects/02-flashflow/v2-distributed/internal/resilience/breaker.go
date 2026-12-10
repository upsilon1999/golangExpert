package resilience

import (
	"errors"
	"sync"
	"time"
)

// ErrCircuitOpen 表示熔断器当前处于 Open（跳闸）状态，触发快速失败以保护下游恢复。
var ErrCircuitOpen = errors.New("circuit breaker is open")

// BreakerState 表达熔断器三态机：Closed（正常）-> Open（跳闸）-> HalfOpen（半开试探）。
type BreakerState int

const (
	StateClosed BreakerState = iota
	StateOpen
	StateHalfOpen
)

func (s BreakerState) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half-open"
	default:
		return "unknown"
	}
}

// CircuitBreaker 并发安全的三态熔断器（对应 Stage 3B 讲授的稳定性模式）。
type CircuitBreaker struct {
	mu                  sync.Mutex
	state               BreakerState
	consecutiveFailures int
	failureThreshold    int
	openTimeout         time.Duration
	openedAt            time.Time
	halfOpenInFlight    bool
	now                 func() time.Time
}

// NewCircuitBreaker 创建三态熔断器。
func NewCircuitBreaker(failureThreshold int, openTimeout time.Duration) *CircuitBreaker {
	if failureThreshold <= 0 {
		failureThreshold = 5
	}
	if openTimeout <= 0 {
		openTimeout = 10 * time.Second
	}
	return &CircuitBreaker{
		state:            StateClosed,
		failureThreshold: failureThreshold,
		openTimeout:      openTimeout,
		now:              time.Now,
	}
}

// State 返回当前状态（线程安全）。
func (cb *CircuitBreaker) State() BreakerState {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return cb.currentStateLocked()
}

func (cb *CircuitBreaker) currentStateLocked() BreakerState {
	if cb.state == StateOpen && cb.now().Sub(cb.openedAt) >= cb.openTimeout {
		return StateHalfOpen
	}
	return cb.state
}

// Execute 在熔断器保护下执行依赖调用。
// 仅当 fn 返回 error 时计为一次失败；成功则清零连续失败计数并关闭熔断。
func (cb *CircuitBreaker) Execute(fn func() error) error {
	if err := cb.beforeRequest(); err != nil {
		return err
	}
	err := fn()
	cb.afterRequest(err == nil)
	return err
}

func (cb *CircuitBreaker) beforeRequest() error {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	st := cb.currentStateLocked()
	switch st {
	case StateClosed:
		return nil
	case StateOpen:
		return ErrCircuitOpen
	case StateHalfOpen:
		// 半开状态只放行 1 个探测请求，避免恢复瞬间大量请求同时打死脆弱的下游
		if cb.halfOpenInFlight {
			return ErrCircuitOpen
		}
		cb.state = StateHalfOpen
		cb.halfOpenInFlight = true
		return nil
	default:
		return nil
	}
}

func (cb *CircuitBreaker) afterRequest(success bool) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if success {
		cb.state = StateClosed
		cb.consecutiveFailures = 0
		cb.halfOpenInFlight = false
		return
	}

	if cb.state == StateHalfOpen {
		// 半开试探失败，立刻重新跳闸并重置冷却计时器
		cb.state = StateOpen
		cb.openedAt = cb.now()
		cb.halfOpenInFlight = false
		return
	}

	cb.consecutiveFailures++
	if cb.consecutiveFailures >= cb.failureThreshold {
		cb.state = StateOpen
		cb.openedAt = cb.now()
	}
}
