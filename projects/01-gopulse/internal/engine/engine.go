package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"example.com/gopulse/internal/client"
	"example.com/gopulse/internal/limiter"
	"example.com/gopulse/internal/metrics"
)

// RequestDoer 遵循 Go“消费方定义小接口”原则：
// engine 只关心如何执行一次请求，不强耦合具体的 *client.Client，便于单元测试注入 Mock 实现。
type RequestDoer interface {
	Do(ctx context.Context, spec client.RequestSpec) client.Outcome
}

// RateLimiter 定义限速器最小抽象，方便单元测试与后续替换为分布式限流实现。
type RateLimiter interface {
	Wait(ctx context.Context) error
}

// Config 定义一次压测任务的全部调度参数。
type Config struct {
	Request       client.RequestSpec
	Concurrency   int
	TotalRequests int           // 总请求数；<= 0 时仅由 Duration 控制结束
	Duration      time.Duration // 持续时长；<= 0 时仅由 TotalRequests 控制结束
	RateLimit     float64       // 目标 QPS；<= 0 表示不限速
	RateBurst     int           // 令牌桶突发容量；<= 0 默认为 1（平滑发包）
	UseResultPool bool          // 是否启用 sync.Pool 复用 Result 对象
	MaxSamples    int           // 延迟分位数采样上限；<= 0 使用默认值
}

// Validate 校验压测参数合法性，在启动任何 Goroutine 前快速失败。
func (c Config) Validate() error {
	if c.Request.URL == "" {
		return errors.New("target URL is required")
	}
	if c.Concurrency <= 0 {
		return fmt.Errorf("concurrency must be > 0, got %d", c.Concurrency)
	}
	if c.TotalRequests <= 0 && c.Duration <= 0 {
		return errors.New("either total requests (-n) or duration (-d) must be > 0")
	}
	if c.RateLimit < 0 {
		return fmt.Errorf("rate limit must be >= 0, got %v", c.RateLimit)
	}
	return nil
}

// Runner 编排 GoPulse 的三段式并发压测流水线：
// Dispatcher（发号器） -> jobs channel -> Worker Pool（N 协程） -> results channel -> Aggregator（单协程汇总）。
type Runner struct {
	doer RequestDoer
}

// NewRunner 创建压测调度器。
func NewRunner(doer RequestDoer) *Runner {
	return &Runner{doer: doer}
}

// Run 执行压测并返回最终汇总报告。
//
// 优雅停机与防死锁核心设计（严格遵守“谁写谁关”通道所有权契约）：
// 1. Dispatcher 独占 jobs 写入权，在达到总请求数或 runCtx 结束时关闭 jobs；
// 2. N 个 Worker 通过 for range jobs 消费任务，把结果写入 results；
// 3. 主流程等待 workersWG.Wait() 确认所有 Worker 全部退出后，安全关闭 results；
// 4. Aggregator 读空 results 直至通道关闭后关闭 aggDone，保证哪怕按下 Ctrl+C，已完成请求也 0 丢失、0 协程泄漏。
func (r *Runner) Run(ctx context.Context, cfg Config) (metrics.Summary, error) {
	if r.doer == nil {
		return metrics.Summary{}, errors.New("request doer is nil")
	}
	if err := cfg.Validate(); err != nil {
		return metrics.Summary{}, err
	}

	// 将“持续时长结束”与“外部信号（如 Ctrl+C）中断”拆分到两层 Context：
	// - ctx：外部生命周期（取消则标记 Interrupted=true）
	// - runCtx：叠加 -d 持续时长后的实际执行上下文
	runCtx := ctx
	var cancel context.CancelFunc
	if cfg.Duration > 0 {
		runCtx, cancel = context.WithTimeout(ctx, cfg.Duration)
		defer cancel()
	}

	var rateLimiter RateLimiter
	if cfg.RateLimit > 0 {
		rateLimiter = limiter.New(cfg.RateLimit, cfg.RateBurst)
	}

	pool := metrics.NewResultPool(cfg.UseResultPool)
	collector := metrics.NewCollector(cfg.MaxSamples)

	jobs := make(chan struct{}, cfg.Concurrency)
	results := make(chan *metrics.Result, cfg.Concurrency*2)
	aggDone := make(chan struct{})

	start := time.Now()

	// Stage 3: 启动单个 Aggregator 协程消费 results，并负责把 *metrics.Result 归还对象池。
	go func() {
		defer close(aggDone)
		for res := range results {
			collector.Record(res)
			pool.Release(res)
		}
	}()

	// Stage 2: 启动固定数量的 Worker Pool 施加显式并发度上限（背压）。
	var workersWG sync.WaitGroup
	workersWG.Add(cfg.Concurrency)
	for range cfg.Concurrency {
		go func() {
			defer workersWG.Done()
			for range jobs {
				// 避免刚被取消时又多发一次已排队任务。
				if runCtx.Err() != nil {
					return
				}
				outcome := r.doer.Do(runCtx, cfg.Request)

				res := pool.Acquire()
				res.Latency = outcome.Latency
				res.StatusCode = outcome.StatusCode
				res.BytesRead = outcome.BytesRead
				res.Err = outcome.Err
				if outcome.Err != nil {
					res.ErrKind = metrics.ClassifyError(outcome.Err)
				}

				// Aggregator 一直持续消费直到 workersWG.Wait() 之后才关闭 results，
				// 因此此处写入永远安全且不会发生 send on closed channel。
				results <- res
			}
		}()
	}

	// Stage 1: Dispatcher 在当前协程发号，结束时立即关闭 jobs 通知所有 Worker 优雅收尾。
	dispatchJobs(runCtx, jobs, cfg.TotalRequests, rateLimiter)

	// 严格按拓扑顺序收尾：先等全部 Worker 退出 -> 关闭 results -> 等 Aggregator 排空结果。
	workersWG.Wait()
	close(results)
	<-aggDone

	elapsed := time.Since(start)
	interrupted := ctx.Err() != nil

	method := cfg.Request.Method
	if method == "" {
		method = "GET"
	}

	return collector.Snapshot(cfg.Request.URL, method, cfg.Concurrency, elapsed, interrupted), nil
}

func dispatchJobs(ctx context.Context, jobs chan<- struct{}, totalRequests int, rl RateLimiter) {
	defer close(jobs)

	for sent := 0; totalRequests <= 0 || sent < totalRequests; sent++ {
		// 先显式检查一次 ctx.Err()：因为在 Go 的 select 中，若 ctx.Done() 与 jobs 写入同时就绪，
		// 运行时会伪随机二选一；先检查可以确保取消后立刻停止派发新任务。
		if ctx.Err() != nil {
			return
		}

		if rl != nil {
			if err := rl.Wait(ctx); err != nil {
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case jobs <- struct{}{}:
		}
	}
}
