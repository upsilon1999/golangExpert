package metrics

import (
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics 统一管理 FlashFlow V1 的 Prometheus 指标。
// 指标命名严格对齐 infra/grafana/provisioning/dashboards/json/golang-expert-overview.json：
//   - http_requests_total（RED: Rate & Errors）
//   - http_request_duration_seconds（RED: Duration 直方图，支撑 P95/P99 分位数）
//   - go_goroutines / go_memstats_heap_alloc_bytes（Go 运行时默认采集器）
// 并额外暴露 flashflow_db_pool_* 与 flashflow_seckill_* 指标，用于在压测时一眼锁定连接池打满根因！
type Metrics struct {
	Registry       *prometheus.Registry
	HTTPRequests   *prometheus.CounterVec
	HTTPDuration   *prometheus.HistogramVec
	HTTPInFlight   prometheus.Gauge
	SeckillOutcome *prometheus.CounterVec
	CacheOutcome   *prometheus.CounterVec
}

// New 创建独立 Prometheus Registry（避免污染全局 DefaultRegisterer，方便并行单元测试互不干扰）。
func New(pool *pgxpool.Pool) *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		Registry: reg,
		HTTPRequests: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "http_requests_total",
				Help: "Total number of HTTP requests handled by FlashFlow V1.",
			},
			[]string{"method", "path", "status"},
		),
		HTTPDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name: "http_request_duration_seconds",
				Help: "HTTP request latency distribution in seconds.",
				// 细分 2ms ~ 5s 桶边界，精准捕获正常 5ms 延迟与连接池阻塞时的 500ms~3s 飙升
				Buckets: []float64{0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0},
			},
			[]string{"method", "path", "status"},
		),
		HTTPInFlight: prometheus.NewGauge(
			prometheus.GaugeOpts{
				Name: "flashflow_http_in_flight_requests",
				Help: "Current number of HTTP requests being served concurrently.",
			},
		),
		SeckillOutcome: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "flashflow_seckill_requests_total",
				Help: "Total seckill attempts partitioned by concurrency mode and business outcome.",
			},
			[]string{"mode", "outcome"},
		),
		CacheOutcome: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "flashflow_cache_requests_total",
				Help: "Redis product cache lookup outcomes (hit, null_hit, miss, error).",
			},
			[]string{"outcome"},
		),
	}

	reg.MustRegister(
		m.HTTPRequests,
		m.HTTPDuration,
		m.HTTPInFlight,
		m.SeckillOutcome,
		m.CacheOutcome,
	)

	if pool != nil {
		reg.MustRegister(newPGXPoolCollector(pool))
	}

	return m
}

// ObserveHTTP 记录单次 HTTP 请求的 RED 指标。
// 注意高基数陷阱：path 必须使用 Gin 路由模板（如 /api/v1/products/:id），绝不能传原始 URL（如 /products/12345）！
func (m *Metrics) ObserveHTTP(method, routePath string, status int, d time.Duration) {
	if m == nil {
		return
	}
	if routePath == "" {
		routePath = "unmatched"
	}
	code := strconv.Itoa(status)
	m.HTTPRequests.WithLabelValues(method, routePath, code).Inc()
	m.HTTPDuration.WithLabelValues(method, routePath, code).Observe(d.Seconds())
}

// RecordSeckill 记录秒杀业务结果分布（success / out_of_stock / conflict / timeout / error）。
func (m *Metrics) RecordSeckill(mode, outcome string) {
	if m == nil {
		return
	}
	m.SeckillOutcome.WithLabelValues(mode, outcome).Inc()
}

// RecordCache 记录商品缓存命中/穿透拦截/回源/降级统计。
func (m *Metrics) RecordCache(outcome string) {
	if m == nil {
		return
	}
	m.CacheOutcome.WithLabelValues(outcome).Inc()
}

// pgxPoolCollector 实现 prometheus.Collector，在每次 Prometheus 抓取 /metrics 时实时读取 pgxpool.Stat()。
type pgxPoolCollector struct {
	pool                   *pgxpool.Pool
	acquiredConns          *prometheus.Desc
	idleConns              *prometheus.Desc
	totalConns             *prometheus.Desc
	maxConns               *prometheus.Desc
	emptyAcquireCount      *prometheus.Desc
	acquireDurationSeconds *prometheus.Desc
}

func newPGXPoolCollector(pool *pgxpool.Pool) *pgxPoolCollector {
	return &pgxPoolCollector{
		pool: pool,
		acquiredConns: prometheus.NewDesc(
			"flashflow_db_pool_acquired_conns",
			"Number of currently acquired PostgreSQL connections in pgxpool.",
			nil, nil,
		),
		idleConns: prometheus.NewDesc(
			"flashflow_db_pool_idle_conns",
			"Number of currently idle PostgreSQL connections in pgxpool.",
			nil, nil,
		),
		totalConns: prometheus.NewDesc(
			"flashflow_db_pool_total_conns",
			"Total number of PostgreSQL connections currently open in pgxpool.",
			nil, nil,
		),
		maxConns: prometheus.NewDesc(
			"flashflow_db_pool_max_conns",
			"Configured maximum number of connections in pgxpool.",
			nil, nil,
		),
		emptyAcquireCount: prometheus.NewDesc(
			"flashflow_db_pool_empty_acquire_total",
			"Cumulative count of acquires that had to wait because the connection pool was full.",
			nil, nil,
		),
		acquireDurationSeconds: prometheus.NewDesc(
			"flashflow_db_pool_acquire_duration_seconds_total",
			"Cumulative time spent waiting to acquire a connection from pgxpool.",
			nil, nil,
		),
	}
}

func (c *pgxPoolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.acquiredConns
	ch <- c.idleConns
	ch <- c.totalConns
	ch <- c.maxConns
	ch <- c.emptyAcquireCount
	ch <- c.acquireDurationSeconds
}

func (c *pgxPoolCollector) Collect(ch chan<- prometheus.Metric) {
	st := c.pool.Stat()
	ch <- prometheus.MustNewConstMetric(c.acquiredConns, prometheus.GaugeValue, float64(st.AcquiredConns()))
	ch <- prometheus.MustNewConstMetric(c.idleConns, prometheus.GaugeValue, float64(st.IdleConns()))
	ch <- prometheus.MustNewConstMetric(c.totalConns, prometheus.GaugeValue, float64(st.TotalConns()))
	ch <- prometheus.MustNewConstMetric(c.maxConns, prometheus.GaugeValue, float64(st.MaxConns()))
	ch <- prometheus.MustNewConstMetric(c.emptyAcquireCount, prometheus.CounterValue, float64(st.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.acquireDurationSeconds, prometheus.CounterValue, st.AcquireDuration().Seconds())
}
