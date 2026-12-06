package monitor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"example.com/gopulse/internal/client"
)

type sequenceDoer struct {
	outcomes []client.Outcome
	idx      atomic.Int64
}

func (d *sequenceDoer) Do(_ context.Context, _ client.RequestSpec) client.Outcome {
	i := int(d.idx.Add(1) - 1)
	if i >= len(d.outcomes) {
		return d.outcomes[len(d.outcomes)-1]
	}
	return d.outcomes[i]
}

// TestMonitor_StateMachineAlertAndRecovery 验证巡检状态机完整闭环：
// HEALTHY -> DEGRADED -> DEGRADED -> ALERTING(仅触发一次告警) -> ALERTING(防告警风暴) -> HEALTHY(触发恢复通知)。
func TestMonitor_StateMachineAlertAndRecovery(t *testing.T) {
	doer := &sequenceDoer{
		outcomes: []client.Outcome{
			{StatusCode: 200, Latency: 2 * time.Millisecond},
			{StatusCode: 503, Latency: 3 * time.Millisecond},
			{Err: errors.New("connection refused"), Latency: 1 * time.Millisecond},
			{StatusCode: 503, Latency: 4 * time.Millisecond}, // 第 3 次连续失败 -> 触发 ALERT
			{StatusCode: 500, Latency: 5 * time.Millisecond}, // 第 4 次连续失败 -> 保持 ALERTING，不再重复告警
			{StatusCode: 200, Latency: 2 * time.Millisecond}, // 恢复健康 -> 触发 RECOVERED
		},
	}

	var events []Event
	mon := NewRunner(doer)
	summary, err := mon.Run(context.Background(), Config{
		Request:       client.RequestSpec{Method: http.MethodGet, URL: "http://mock.local/health"},
		Interval:      5 * time.Millisecond,
		FailThreshold: 3,
		ExpectStatus:  200,
		MaxProbes:     6,
	}, func(ev Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("monitor Run failed: %v", err)
	}

	if len(events) != 6 {
		t.Fatalf("expected 6 events, got %d", len(events))
	}

	wantStates := []State{StateHealthy, StateDegraded, StateDegraded, StateAlerting, StateAlerting, StateHealthy}
	for i, want := range wantStates {
		if events[i].State != want {
			t.Fatalf("event #%d state = %s, want %s", i+1, events[i].State, want)
		}
	}

	if !events[3].AlertTriggered {
		t.Fatal("expected event #4 (3rd consecutive failure) to trigger alert")
	}
	if events[4].AlertTriggered {
		t.Fatal("expected event #5 (still alerting) NOT to re-trigger alert (prevent alert storm)")
	}
	if !events[5].Recovered {
		t.Fatal("expected event #6 to emit recovery notification")
	}

	if summary.AlertsTriggered != 1 || summary.Recoveries != 1 {
		t.Fatalf("unexpected alert/recovery counts: alerts=%d recoveries=%d", summary.AlertsTriggered, summary.Recoveries)
	}
	if summary.HealthyProbes != 2 || summary.UnhealthyProbes != 4 {
		t.Fatalf("unexpected probe counts: healthy=%d unhealthy=%d", summary.HealthyProbes, summary.UnhealthyProbes)
	}
	if summary.FinalState != StateHealthy {
		t.Fatalf("FinalState = %s, want HEALTHY", summary.FinalState)
	}
}

func TestMonitor_CancelGracefully(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	httpClient := client.New(client.DefaultConfig(2))
	t.Cleanup(httpClient.CloseIdleConnections)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mon := NewRunner(httpClient)
	summary, err := mon.Run(ctx, Config{
		Request:       client.RequestSpec{Method: http.MethodGet, URL: srv.URL},
		Interval:      10 * time.Millisecond,
		FailThreshold: 2,
		ExpectStatus:  0, // 接受任意 2xx
		MaxProbes:     0, // 无限巡检，由回调中取消 ctx 停止
	}, func(ev Event) {
		if ev.Sequence >= 3 {
			cancel()
		}
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if !summary.Interrupted {
		t.Fatal("expected Interrupted=true on context cancel")
	}
	if summary.TotalProbes < 3 {
		t.Fatalf("expected at least 3 probes before cancel, got %d", summary.TotalProbes)
	}
}
