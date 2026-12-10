package metrics

import (
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics 统一管理 FlashFlow V2 Order API 的 Prometheus 指标。
// 指标名称 100% 兼容 infra/grafana/provisioning/dashboards/json/golang-expert-overview.json，
// 并新增 V2 分布式关键观测指标（限流拦截、singleflight 合并、Lua 预扣结果、Outbox 待发积压）。
type Metrics struct {
	Registry            *prometheus.Registry
	HTTPRequests        *prometheus.CounterVec
	HTTPDuration        *prometheus.HistogramVec
	HTTPInFlight        prometheus.Gauge
	SeckillOutcome      *prometheus.CounterVec
	CacheOutcome        *prometheus.CounterVec
	SingleflightShared  prometheus.Counter
	RateLimitRejected   prometheus.Counter
	OutboxPending       prometheus.Gauge
}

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
				Help: "Total number of HTTP requests handled by FlashFlow V2 Order API.",
			},
			[]string{"method", "path", "status"},
		),
		HTTPDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "http_request_duration_seconds",
				Help:    "HTTP request latency distribution in seconds.",
				Buckets: []float64{0.001, 0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5},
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
				Name: "flashflow_v2_seckill_requests_total",
				Help: "Total V2 seckill attempts partitioned by outcome (accepted, out_of_stock, duplicate, rate_limited, error).",
			},
			[]string{"outcome"},
		),
		CacheOutcome: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "flashflow_cache_requests_total",
				Help: "Redis product cache lookup outcomes (hit, null_hit, miss, error).",
			},
			[]string{"outcome"},
		),
		SingleflightShared: prometheus.NewCounter(
			prometheus.CounterOpts{
				Name: "flashflow_v2_singleflight_shared_total",
				Help: "Number of concurrent cache-miss requests coalesced by singleflight without hitting PostgreSQL.",
			},
		),
		RateLimitRejected: prometheus.NewCounter(
			prometheus.CounterOpts{
				Name: "flashflow_v2_ratelimit_rejected_total",
				Help: "Number of HTTP requests rejected with 429 by the token bucket rate limiter.",
			},
		),
		OutboxPending: prometheus.NewGauge(
			prometheus.GaugeOpts{
				Name: "flashflow_v2_outbox_pending",
				Help: "Current number of PENDING/PROCESSING outbox events waiting to be relayed to Redpanda.",
			},
		),
	}

	reg.MustRegister(
		m.HTTPRequests,
		m.HTTPDuration,
		m.HTTPInFlight,
		m.SeckillOutcome,
		m.CacheOutcome,
		m.SingleflightShared,
		m.RateLimitRejected,
		m.OutboxPending,
	)

	if pool != nil {
		reg.MustRegister(newPGXPoolCollector(pool))
	}

	return m
}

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

func (m *Metrics) RecordSeckill(outcome string) {
	if m == nil {
		return
	}
	m.SeckillOutcome.WithLabelValues(outcome).Inc()
}

func (m *Metrics) RecordCache(outcome string) {
	if m == nil {
		return
	}
	m.CacheOutcome.WithLabelValues(outcome).Inc()
}

func (m *Metrics) IncSingleflightShared() {
	if m == nil {
		return
	}
	m.SingleflightShared.Inc()
}

func (m *Metrics) IncRateLimitRejected() {
	if m == nil {
		return
	}
	m.RateLimitRejected.Inc()
}

func (m *Metrics) SetOutboxPending(n float64) {
	if m == nil {
		return
	}
	m.OutboxPending.Set(n)
}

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
