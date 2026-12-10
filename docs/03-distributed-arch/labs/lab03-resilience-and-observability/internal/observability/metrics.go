package observability

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// HTTPMetrics 暴露符合 RED 方法（Rate / Errors / Duration）的 Prometheus 核心指标。
// 指标名称严格对齐 infra/grafana/provisioning/dashboards/json/golang-expert-overview.json：
//   - http_requests_total
//   - http_request_duration_seconds_bucket
type HTTPMetrics struct {
	Registry        *prometheus.Registry
	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	InFlight        prometheus.Gauge
}

// NewHTTPMetrics 创建独立 Registry（避免多个测试污染全局 DefaultRegisterer），
// 同时注册 Go Runtime 指标（go_goroutines / go_memstats_heap_alloc_bytes）与业务 RED 指标。
func NewHTTPMetrics() *HTTPMetrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	// 严格防高基数（Cardinality Explosion）红线：
	// route 标签只放路由模板（如 "/api/orders/{id}"），绝不放真实 URL（如 "/api/orders/987654"）或 user_id！
	reqs := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests processed, partitioned by method, route template, and status code.",
	}, []string{"method", "route", "status"})

	dur := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_request_duration_seconds",
		Help: "HTTP request latency distribution in seconds.",
		// 根据 Web API 延迟分布精细设桶（5ms ~ 5s），兼顾 P95/P99 精度与内存开销
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0},
	}, []string{"method", "route"})

	inFlight := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "http_requests_in_flight",
		Help: "Current number of in-flight HTTP requests being served.",
	})

	reg.MustRegister(reqs, dur, inFlight)
	return &HTTPMetrics{
		Registry:        reg,
		RequestsTotal:   reqs,
		RequestDuration: dur,
		InFlight:        inFlight,
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// InstrumentMiddleware 包装单个路由处理器，传入固定 routeTemplate（而非 r.URL.Path）彻底杜绝高基数爆炸。
func (m *HTTPMetrics) InstrumentMiddleware(routeTemplate string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		m.InFlight.Inc()
		defer m.InFlight.Dec()

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		elapsed := time.Since(start).Seconds()
		m.RequestsTotal.WithLabelValues(r.Method, routeTemplate, strconv.Itoa(rec.status)).Inc()
		m.RequestDuration.WithLabelValues(r.Method, routeTemplate).Observe(elapsed)
	})
}
