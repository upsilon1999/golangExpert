package monitor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"example.com/gopulse/internal/client"
)

// State 表示被巡检目标当前的健康状态机节点。
type State string

const (
	StateHealthy  State = "HEALTHY"
	StateDegraded State = "DEGRADED"
	StateAlerting State = "ALERTING"
)

// RequestDoer 消费方定义的小接口，便于测试中注入可控探活桩。
type RequestDoer interface {
	Do(ctx context.Context, spec client.RequestSpec) client.Outcome
}

// Config 定义周期健康巡检配置。
type Config struct {
	Request       client.RequestSpec
	Interval      time.Duration // 两次探活之间的时间间隔
	FailThreshold int           // 连续失败达到该次数时触发告警（防瞬时抖动误报）
	ExpectStatus  int           // 期望 HTTP 状态码；0 表示接受任意 2xx
	MaxProbes     int           // 最大探活次数；<= 0 表示持续巡检直至 ctx 取消
}

// Validate 校验巡检参数。
func (c Config) Validate() error {
	if c.Request.URL == "" {
		return errors.New("target URL is required")
	}
	if c.Interval <= 0 {
		return fmt.Errorf("interval must be > 0, got %v", c.Interval)
	}
	if c.FailThreshold <= 0 {
		return fmt.Errorf("fail threshold must be > 0, got %d", c.FailThreshold)
	}
	if c.ExpectStatus < 0 || c.ExpectStatus > 599 {
		return fmt.Errorf("expect status must be 0 (any 2xx) or 100..599, got %d", c.ExpectStatus)
	}
	return nil
}

// Event 记录单次健康探活的详细结果与状态机跃迁事件。
type Event struct {
	Sequence            int           `json:"sequence"`
	Timestamp           time.Time     `json:"timestamp"`
	URL                 string        `json:"url"`
	StatusCode          int           `json:"status_code"`
	Latency             time.Duration `json:"latency_ns"`
	Healthy             bool          `json:"healthy"`
	ConsecutiveFailures int           `json:"consecutive_failures"`
	State               State         `json:"state"`
	AlertTriggered      bool          `json:"alert_triggered"`
	Recovered           bool          `json:"recovered"`
	Error               string        `json:"error,omitempty"`
}

// Summary 汇总一次完整巡检会话的可用率与告警统计。
type Summary struct {
	TargetURL       string        `json:"target_url"`
	Duration        time.Duration `json:"duration_ns"`
	DurationSec     float64       `json:"duration_sec"`
	TotalProbes     int           `json:"total_probes"`
	HealthyProbes   int           `json:"healthy_probes"`
	UnhealthyProbes int           `json:"unhealthy_probes"`
	AvailabilityPct float64       `json:"availability_pct"`
	AlertsTriggered int           `json:"alerts_triggered"`
	Recoveries      int           `json:"recoveries"`
	FinalState      State         `json:"final_state"`
	Interrupted     bool          `json:"interrupted"`
}

// Observer 接收每次探活事件，可用于实时打印终端日志或接入外部通知渠道。
type Observer func(Event)

// Runner 驱动健康巡检状态机。
type Runner struct {
	doer RequestDoer
}

// NewRunner 创建巡检执行器。
func NewRunner(doer RequestDoer) *Runner {
	return &Runner{doer: doer}
}

// Run 执行持续健康巡检，直到达到 MaxProbes 或 ctx 被取消（如按下 Ctrl+C）。
func (r *Runner) Run(ctx context.Context, cfg Config, onEvent Observer) (Summary, error) {
	if r.doer == nil {
		return Summary{}, errors.New("request doer is nil")
	}
	if err := cfg.Validate(); err != nil {
		return Summary{}, err
	}

	start := time.Now()
	state := StateHealthy
	consecutiveFails := 0

	var (
		totalProbes     int
		healthyProbes   int
		unhealthyProbes int
		alertsTriggered int
		recoveries      int
	)

	// 先立刻执行第 1 次探测，避免用户启动命令后干等一个完整的 interval 才看到首条输出。
	probeOnce := func(seq int) {
		outcome := r.doer.Do(ctx, cfg.Request)
		ok, reason := evaluateOutcome(outcome, cfg.ExpectStatus)

		totalProbes++
		ev := Event{
			Sequence:   seq,
			Timestamp:  time.Now(),
			URL:        cfg.Request.URL,
			StatusCode: outcome.StatusCode,
			Latency:    outcome.Latency,
			Healthy:    ok,
			Error:      reason,
		}

		if ok {
			healthyProbes++
			if state == StateAlerting {
				ev.Recovered = true
				recoveries++
			}
			consecutiveFails = 0
			state = StateHealthy
		} else {
			unhealthyProbes++
			consecutiveFails++
			if consecutiveFails >= cfg.FailThreshold {
				// 仅在刚跃迁进 ALERTING 的那一刻置 AlertTriggered=true，防止每次失败都重复轰炸告警。
				if state != StateAlerting {
					ev.AlertTriggered = true
					alertsTriggered++
				}
				state = StateAlerting
			} else {
				state = StateDegraded
			}
		}

		ev.ConsecutiveFailures = consecutiveFails
		ev.State = state

		if onEvent != nil {
			onEvent(ev)
		}
	}

	if ctx.Err() == nil {
		probeOnce(1)
	}

	if cfg.MaxProbes == 1 || ctx.Err() != nil {
		return buildSummary(cfg.Request.URL, start, totalProbes, healthyProbes, unhealthyProbes, alertsTriggered, recoveries, state, ctx.Err() != nil), nil
	}

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()

	for seq := 2; cfg.MaxProbes <= 0 || seq <= cfg.MaxProbes; seq++ {
		select {
		case <-ctx.Done():
			return buildSummary(cfg.Request.URL, start, totalProbes, healthyProbes, unhealthyProbes, alertsTriggered, recoveries, state, true), nil
		case <-ticker.C:
			if ctx.Err() != nil {
				return buildSummary(cfg.Request.URL, start, totalProbes, healthyProbes, unhealthyProbes, alertsTriggered, recoveries, state, true), nil
			}
			probeOnce(seq)
		}
	}

	return buildSummary(cfg.Request.URL, start, totalProbes, healthyProbes, unhealthyProbes, alertsTriggered, recoveries, state, ctx.Err() != nil), nil
}

func evaluateOutcome(o client.Outcome, expectStatus int) (bool, string) {
	if o.Err != nil {
		return false, o.Err.Error()
	}
	if expectStatus == 0 {
		if o.StatusCode >= 200 && o.StatusCode < 300 {
			return true, ""
		}
		return false, fmt.Sprintf("unexpected status %d (expected 2xx)", o.StatusCode)
	}
	if o.StatusCode == expectStatus {
		return true, ""
	}
	return false, fmt.Sprintf("unexpected status %d (expected %d)", o.StatusCode, expectStatus)
}

func buildSummary(url string, start time.Time, total, healthy, unhealthy, alerts, recoveries int, finalState State, interrupted bool) Summary {
	elapsed := time.Since(start)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	avail := 0.0
	if total > 0 {
		avail = float64(healthy) * 100.0 / float64(total)
	}
	return Summary{
		TargetURL:       url,
		Duration:        elapsed,
		DurationSec:     elapsed.Seconds(),
		TotalProbes:     total,
		HealthyProbes:   healthy,
		UnhealthyProbes: unhealthy,
		AvailabilityPct: avail,
		AlertsTriggered: alerts,
		Recoveries:      recoveries,
		FinalState:      finalState,
		Interrupted:     interrupted,
	}
}
