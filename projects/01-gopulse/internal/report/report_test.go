package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"example.com/gopulse/internal/metrics"
	"example.com/gopulse/internal/monitor"
)

func TestRenderLoadSummary_TextAndJSON(t *testing.T) {
	summary := metrics.Summary{
		TargetURL:        "http://127.0.0.1:18080/work",
		Method:           "GET",
		Concurrency:      16,
		Interrupted:      true,
		Duration:         2 * time.Second,
		DurationSec:      2.0,
		TotalRequests:    200,
		SuccessRequests:  195,
		HTTPFailRequests: 3,
		TransportErrors:  2,
		SuccessRatePct:   97.5,
		RPS:              100.0,
		TotalBytes:       204800,
		ThroughputKBps:   100.0,
		MinLatency:       2 * time.Millisecond,
		MeanLatency:      15 * time.Millisecond,
		P50Latency:       12 * time.Millisecond,
		P90Latency:       25 * time.Millisecond,
		P95Latency:       40 * time.Millisecond,
		P99Latency:       80 * time.Millisecond,
		MaxLatency:       120 * time.Millisecond,
		StatusCodes:      map[int]int64{200: 195, 503: 3},
		ErrorKinds:       map[string]int64{"timeout": 2},
		Histogram: []metrics.Bucket{
			{Label: "< 10ms", Count: 80},
			{Label: "10ms - 50ms", Count: 110},
			{Label: "50ms - 100ms", Count: 10},
		},
	}

	var textBuf bytes.Buffer
	if err := RenderLoadSummaryText(&textBuf, summary); err != nil {
		t.Fatalf("RenderLoadSummaryText failed: %v", err)
	}
	text := textBuf.String()
	for _, mustContain := range []string{"阶段报告", "http://127.0.0.1:18080/work", "P99", "[200] : 195", "timeout"} {
		if !strings.Contains(text, mustContain) {
			t.Errorf("text report missing %q:\n%s", mustContain, text)
		}
	}

	var jsonBuf bytes.Buffer
	if err := RenderLoadSummaryJSON(&jsonBuf, summary); err != nil {
		t.Fatalf("RenderLoadSummaryJSON failed: %v", err)
	}
	if strings.Contains(jsonBuf.String(), `\u003c`) {
		t.Fatalf("expected unescaped '<' in JSON output, got:\n%s", jsonBuf.String())
	}
	var decoded metrics.Summary
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("failed to decode rendered JSON: %v", err)
	}
	if decoded.TotalRequests != 200 || !decoded.Interrupted {
		t.Fatalf("unexpected decoded summary: %+v", decoded)
	}
}

func TestRenderMonitor_TextAndJSON(t *testing.T) {
	ev := monitor.Event{
		Sequence:            4,
		Timestamp:           time.Now(),
		URL:                 "http://127.0.0.1:18080/flaky",
		StatusCode:          503,
		Latency:             12 * time.Millisecond,
		Healthy:             false,
		ConsecutiveFailures: 3,
		State:               monitor.StateAlerting,
		AlertTriggered:      true,
		Error:               "unexpected status 503",
	}

	var buf bytes.Buffer
	if err := RenderMonitorEventText(&buf, ev); err != nil {
		t.Fatalf("RenderMonitorEventText failed: %v", err)
	}
	if !strings.Contains(buf.String(), "[ALERT]") {
		t.Fatalf("expected [ALERT] marker in monitor output, got: %s", buf.String())
	}

	var jbuf bytes.Buffer
	if err := RenderMonitorEventJSON(&jbuf, ev); err != nil {
		t.Fatalf("RenderMonitorEventJSON failed: %v", err)
	}
	var decoded monitor.Event
	if err := json.Unmarshal(jbuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid monitor event JSON: %v", err)
	}
	if !decoded.AlertTriggered || decoded.State != monitor.StateAlerting {
		t.Fatalf("unexpected decoded event: %+v", decoded)
	}
}
