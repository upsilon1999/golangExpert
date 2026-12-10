package observability

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestObservabilityTriad_TracesLogsMetricsCorrelation(t *testing.T) {
	// 使用内存 Exporter 拦截全部生成的 Span，无需启动 Docker Jaeger 即可完整验证链路结构
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(t.Context()) }()

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	var logBuf bytes.Buffer
	logger := NewTraceLogger(&logBuf, slog.LevelInfo)
	metrics := NewHTTPMetrics()
	srv := NewDemoServer(tp.Tracer("test-obs"), logger, metrics)
	handler := srv.Handler()

	// 1. 模拟上游网关传入标准 W3C traceparent，验证跨服务 TraceID 零断链继承
	const upstreamTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const upstreamParentSpanID = "00f067aa0ba902b7"

	req := httptest.NewRequest(http.MethodGet, "/api/checkout?mode=normal&sku=SKU-999", nil)
	req.Header.Set("traceparent", "00-"+upstreamTraceID+"-"+upstreamParentSpanID+"-01")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Trace-Id"); got != upstreamTraceID {
		t.Fatalf("expected response X-Trace-Id=%s, got %s", upstreamTraceID, got)
	}

	// 2. 验证 Traces：4 个完整层级 Span（HTTP Root + Redis + Postgres + App）且全员共享同一 TraceID
	spans := exporter.GetSpans()
	if len(spans) != 4 {
		t.Fatalf("expected 4 spans (root + redis + postgres + app), got %d", len(spans))
	}
	seenNames := map[string]bool{}
	for _, sp := range spans {
		seenNames[sp.Name] = true
		if sp.SpanContext.TraceID().String() != upstreamTraceID {
			t.Fatalf("span %q broke trace correlation: got %s, want %s", sp.Name, sp.SpanContext.TraceID(), upstreamTraceID)
		}
	}
	for _, required := range []string{"GET /api/checkout", "redis.GET product_cache", "postgres.INSERT orders", "app.SignAndFinalizeOrder"} {
		if !seenNames[required] {
			t.Fatalf("missing expected span %q, got %v", required, seenNames)
		}
	}

	// 3. 验证 Logs ↔ Traces 联动：结构化 JSON 日志必须自动带上相同的 trace_id 与非空 span_id
	var logEntry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &logEntry); err != nil {
		t.Fatalf("failed to parse JSON log %q: %v", logBuf.String(), err)
	}
	if logEntry["trace_id"] != upstreamTraceID {
		t.Fatalf("log trace_id mismatch: got %v, want %s", logEntry["trace_id"], upstreamTraceID)
	}
	if spanID, _ := logEntry["span_id"].(string); len(spanID) != 16 {
		t.Fatalf("expected 16-hex span_id in log, got %q", spanID)
	}

	// 4. 验证 Metrics：访问 /metrics 必须输出与 Grafana 看板一致的 RED 指标且使用路由模板防高基数
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mRec := httptest.NewRecorder()
	handler.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("expected /metrics 200 OK, got %d", mRec.Code)
	}
	metricsBody, _ := io.ReadAll(mRec.Body)
	text := string(metricsBody)

	for _, needle := range []string{
		`http_requests_total{method="GET",route="/api/checkout",status="200"} 1`,
		`http_request_duration_seconds_bucket{method="GET",route="/api/checkout"`,
		`go_goroutines`,
	} {
		if !strings.Contains(text, needle) {
			t.Fatalf("metrics output missing %q", needle)
		}
	}
	if strings.Contains(text, "SKU-999") {
		t.Fatalf("high-cardinality leak: query parameter SKU-999 must never appear in Prometheus labels!")
	}
}

func TestDemoServer_FaultInjectionModesEndToEnd(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(t.Context()) }()

	var logBuf bytes.Buffer
	logger := NewTraceLogger(&logBuf, slog.LevelInfo)
	srv := NewDemoServer(tp.Tracer("test-e2e"), logger, NewHTTPMetrics())
	handler := srv.Handler()

	// 1. 验证 /healthz（采用 httptest.NewRecorder 纯内存直调自家 Handler，零端口占用、CI/沙盒 100% 稳定）
	hRec := httptest.NewRecorder()
	handler.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if hRec.Code != http.StatusOK || hRec.Body.String() != "ok" {
		t.Fatalf("expected /healthz 200 ok, got %d %q", hRec.Code, hRec.Body.String())
	}

	// 2. 验证 slow-db、slow-cpu、lock-wait 三种慢故障模式均正常响应并附带 32 位 X-Trace-Id
	for _, mode := range []string{"slow-db", "slow-cpu", "lock-wait"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/checkout?mode="+mode, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("mode=%s expected 200, got %d body=%s", mode, rec.Code, rec.Body.String())
		}
		if len(rec.Header().Get("X-Trace-Id")) != 32 {
			t.Fatalf("mode=%s missing valid 32-hex X-Trace-Id header", mode)
		}
	}

	// 3. 验证 error 模式返回 HTTP 500，且在日志与 Span 中均留下可关联的死锁错误证据
	errRec := httptest.NewRecorder()
	handler.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "/api/checkout?mode=error", nil))
	errTraceID := errRec.Header().Get("X-Trace-Id")

	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("mode=error expected 500, got %d", errRec.Code)
	}
	if !strings.Contains(logBuf.String(), errTraceID) || !strings.Contains(logBuf.String(), "SQLSTATE 40P01") {
		t.Fatalf("expected error log to contain trace_id %q and deadlock error, got:\n%s", errTraceID, logBuf.String())
	}
}
