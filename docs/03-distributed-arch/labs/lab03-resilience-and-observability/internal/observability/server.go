package observability

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DemoServer 模拟一条包含 Redis 缓存查询 -> 数据库下单 -> 下游库存校验的多层 HTTP 服务，
// 并支持通过 ?mode=normal|slow-db|slow-cpu|lock-wait|error 注入可控慢故障，
// 供学员配合 Jaeger + Prometheus + Grafana + slog + pprof 演练《接口变慢 10 分钟排障 SOP》。
type DemoServer struct {
	tracer    trace.Tracer
	logger    *slog.Logger
	metrics   *HTTPMetrics
	hotLock   sync.Mutex
	baseDelay time.Duration
}

// NewDemoServer 构建带 Trace / Metrics / 日志联动的可观测演示服务。
func NewDemoServer(tracer trace.Tracer, logger *slog.Logger, metrics *HTTPMetrics) *DemoServer {
	if tracer == nil {
		tracer = otel.Tracer("lab03-obs-demo")
	}
	if metrics == nil {
		metrics = NewHTTPMetrics()
	}
	return &DemoServer{
		tracer:    tracer,
		logger:    logger,
		metrics:   metrics,
		baseDelay: 8 * time.Millisecond,
	}
}

// Handler 返回挂载了 /api/checkout、/healthz 与 /metrics 的完整路由处理器。
func (s *DemoServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	checkoutHandler := s.traceMiddleware("/api/checkout", http.HandlerFunc(s.handleCheckout))
	mux.Handle("GET /api/checkout", s.metrics.InstrumentMiddleware("/api/checkout", checkoutHandler))
	return mux
}

// traceMiddleware 从入站 HTTP Header 提取上游 W3C traceparent（如果有），创建根/子 Span，
// 并在响应头回传 X-Trace-Id 方便前端/压测脚本/学员一键复制去 Jaeger 检索整条火焰图。
func (s *DemoServer) traceMiddleware(routeTemplate string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := s.tracer.Start(ctx, r.Method+" "+routeTemplate,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.method", r.Method),
				attribute.String("http.route", routeTemplate),
			),
		)
		defer span.End()

		if sc := span.SpanContext(); sc.IsValid() {
			w.Header().Set("X-Trace-Id", sc.TraceID().String())
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *DemoServer) handleCheckout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "normal"
	}
	skuID := r.URL.Query().Get("sku")
	if skuID == "" {
		skuID = "SKU-GPU-4090"
	}

	rootSpan := trace.SpanFromContext(ctx)
	rootSpan.SetAttributes(
		attribute.String("checkout.mode", mode),
		attribute.String("checkout.sku_id", skuID),
	)

	// 第 1 步：查 Redis 缓存
	if err := s.stepRedisCache(ctx, skuID); err != nil {
		s.writeError(ctx, w, http.StatusBadGateway, err)
		return
	}

	// 第 2 步：写 PostgreSQL 订单（支持注入 slow-db 模拟缺索引全表扫描，或 error 模拟下游异常）
	if err := s.stepPostgresWrite(ctx, skuID, mode); err != nil {
		s.writeError(ctx, w, http.StatusInternalServerError, err)
		return
	}

	// 第 3 步：本地计算或锁竞争（支持注入 slow-cpu 供 pprof CPU 抓捕，或 lock-wait 供 Mutex 剖析）
	s.stepAppCompute(ctx, mode)

	traceID := rootSpan.SpanContext().TraceID().String()
	s.logger.InfoContext(ctx, "checkout completed",
		slog.String("mode", mode),
		slog.String("sku_id", skuID),
	)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"mode":     mode,
		"sku_id":   skuID,
		"trace_id": traceID,
	})
}

func (s *DemoServer) stepRedisCache(ctx context.Context, skuID string) error {
	_, span := s.tracer.Start(ctx, "redis.GET product_cache",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system", "redis"),
			attribute.String("db.statement", "GET product:"+skuID),
		),
	)
	defer span.End()

	time.Sleep(s.baseDelay / 2)
	return nil
}

func (s *DemoServer) stepPostgresWrite(ctx context.Context, skuID, mode string) error {
	ctx, span := s.tracer.Start(ctx, "postgres.INSERT orders",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system", "postgresql"),
			attribute.String("db.operation", "INSERT"),
			attribute.String("db.sql.table", "orders"),
		),
	)
	defer span.End()

	switch mode {
	case "slow-db":
		// 模拟未建联合索引或深分页引起的 220ms 慢 SQL，Jaeger 火焰图上此 Span 会异常刺眼！
		span.SetAttributes(attribute.String("db.hint", "simulated_seq_scan_missing_index"))
		time.Sleep(220 * time.Millisecond)
		s.logger.WarnContext(ctx, "slow database query detected",
			slog.String("sku_id", skuID),
			slog.Int("elapsed_ms", 220),
		)
	case "error":
		err := errors.New("pq: deadlock detected (SQLSTATE 40P01)")
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	default:
		time.Sleep(s.baseDelay)
	}
	return nil
}

func (s *DemoServer) stepAppCompute(ctx context.Context, mode string) {
	_, span := s.tracer.Start(ctx, "app.SignAndFinalizeOrder")
	defer span.End()

	switch mode {
	case "slow-cpu":
		// 模拟 Go 应用层突发 CPU 热点（如热循环里重复做哈希/正则编译），配合 pprof CPU 剖析定位
		data := []byte("golangExpert-cpu-hotspot-payload")
		var sum [32]byte
		for i := 0; i < 60000; i++ {
			sum = sha256.Sum256(data)
			data = sum[:]
		}
		span.SetAttributes(attribute.Int("compute.rounds", 60000))
	case "lock-wait":
		// 模拟全局粗粒度 Mutex 锁竞争：多个并发请求在此排队，CPU 利用率很低但 RT 飙升！
		s.hotLock.Lock()
		defer s.hotLock.Unlock()
		time.Sleep(80 * time.Millisecond)
		span.SetAttributes(attribute.String("lock.contention", "global_hot_mutex"))
	default:
		time.Sleep(s.baseDelay / 2)
	}
}

func (s *DemoServer) writeError(ctx context.Context, w http.ResponseWriter, status int, err error) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	s.logger.ErrorContext(ctx, "checkout failed", slog.String("error", err.Error()))
	http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), status)
}
