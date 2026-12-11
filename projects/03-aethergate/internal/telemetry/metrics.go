package telemetry

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics 封装 AetherGate 全部 Prometheus 业务与网关观测指标（挂在独立 Registry，便于单元测试零冲突）。
//
// 【生产级架构权衡：Prometheus 指标基数（Cardinality）控制红线】
//  1. 什么是指标基数爆炸？
//     Prometheus 为每一组唯一的“指标名 + Label 键值组合”在内存中维护一条独立时序（Time Series）。
//     本教学项目在中小规模 B2B 演示场景（租户数 < 100）下，为了能在 Grafana 面板中直观对比
//     `tenant-demo` 与 `tenant-tight` 的 Token 消耗、USD 成本、429 限流与客户端断连止损，刻意在
//     `LLMTokensTotal`、`LLMCostMicroUSD`、`LLMClientCancels`、`RateLimitRejects` 中保留了 `tenant_id` Label。
//  2. 大规模多租户生产的演进边界：
//     一旦线上扩展至 10 万级多租户（例如 100,000 tenant × 20 model × 3 provider × 2 token_type = 1,200 万条活跃时序），
//     直接把无界 `tenant_id` / `user_id` / `request_id` 塞进 Prometheus Label 会迅速打爆 Prometheus TSDB 内存（OOM）并拖垮查询！
//     生产级改造方案：
//     - 实时监控指标（Prometheus）：将 `tenant_id` 降维为有限枚举的 `tenant_tier`（如 `free` / `pro` / `enterprise`）或仅对 Top-N 大客户打标（其余归入 `other`）；
//     - 精确多租户计费与明细下钻：统一由异步计费账本（`internal/billing`）写入 PostgreSQL `usage_records`（或 OLAP 如 ClickHouse）按需聚合查询，绝不用 Prometheus 充当财务数据库。
//  3. 路由 Path 基数防护：
//     `HTTPRequestsTotal` / `HTTPRequestDuration` 的 `path` Label 在 `internal/transport/http/router.go` 中严格使用
//     `c.FullPath()` 路由模板（如 `/api/v1/agent/runs/:id`），严禁直接塞入带 UUID 的 `c.Request.URL.Path`。
type Metrics struct {
	Registry *prometheus.Registry

	HTTPRequestsTotal   *prometheus.CounterVec
	HTTPRequestDuration *prometheus.HistogramVec

	LLMTTFTSeconds      *prometheus.HistogramVec
	LLMTokensTotal      *prometheus.CounterVec
	LLMCostMicroUSD     *prometheus.CounterVec
	LLMFallbacksTotal   *prometheus.CounterVec
	LLMClientCancels    *prometheus.CounterVec
	RateLimitRejects    *prometheus.CounterVec
	ActiveStreams       prometheus.Gauge
	BillingQueueDepth   prometheus.Gauge
	BillingFlushedTotal prometheus.Counter
	BillingDroppedTotal prometheus.Counter

	// 阶段 B（RAG + Agent + 异步队列）业务可观测指标
	RAGIngestTotal       *prometheus.CounterVec
	RAGChunksCreated     prometheus.Counter
	RAGSearchDuration    prometheus.Histogram
	AgentRunsTotal       *prometheus.CounterVec
	AgentStepsTotal      *prometheus.CounterVec
	AgentToolDuration    *prometheus.HistogramVec
	WorkerTasksProcessed *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()

	m := &Metrics{
		Registry: reg,
		HTTPRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_http_requests_total",
			Help: "Total HTTP requests handled by AetherGate.",
		}, []string{"method", "path", "status"}),

		HTTPRequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "aethergate_http_request_duration_seconds",
			Help:    "HTTP request latency distribution in seconds.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 60},
		}, []string{"method", "path"}),

		LLMTTFTSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "aethergate_llm_ttft_seconds",
			Help:    "Time To First Token (TTFT) latency per provider and model.",
			Buckets: []float64{0.02, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
		}, []string{"provider", "model"}),

		LLMTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_llm_tokens_total",
			Help: "Total LLM tokens consumed by tenant, model, provider and direction (prompt/completion).",
		}, []string{"tenant_id", "model", "provider", "type"}),

		LLMCostMicroUSD: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_llm_cost_micro_usd_total",
			Help: "Cumulative LLM cost in integer MicroUSD (1 USD = 1,000,000 MicroUSD).",
		}, []string{"tenant_id", "model", "provider"}),

		LLMFallbacksTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_llm_fallbacks_total",
			Help: "Number of upstream fallback switches triggered before first byte.",
		}, []string{"from_provider", "to_provider", "reason"}),

		LLMClientCancels: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_llm_client_cancels_total",
			Help: "Number of streaming requests canceled mid-stream by client disconnect (cost-saving stop).",
		}, []string{"tenant_id", "provider"}),

		RateLimitRejects: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_ratelimit_rejections_total",
			Help: "Total requests rejected by RPM or TPM rate limiter.",
		}, []string{"tenant_id", "reason"}),

		ActiveStreams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "aethergate_active_sse_streams",
			Help: "Current number of active SSE streaming connections.",
		}),

		BillingQueueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "aethergate_billing_queue_depth",
			Help: "Current buffered records waiting in async billing ledger.",
		}),

		BillingFlushedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "aethergate_billing_flushed_records_total",
			Help: "Total billing records successfully persisted to repository.",
		}),

		BillingDroppedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "aethergate_billing_dropped_records_total",
			Help: "Total billing records dropped due to full queue (P0 alert metric).",
		}),

		RAGIngestTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_rag_ingest_total",
			Help: "Total RAG document ingestion jobs by final status (ready/failed).",
		}, []string{"status"}),

		RAGChunksCreated: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "aethergate_rag_chunks_created_total",
			Help: "Total RAG document chunks embedded and persisted.",
		}),

		RAGSearchDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "aethergate_rag_hybrid_search_duration_seconds",
			Help:    "Latency distribution of pgvector + full-text RRF hybrid search.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
		}),

		AgentRunsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_agent_runs_total",
			Help: "Total Agent asynchronous runs by terminal status (COMPLETED/FAILED/TIMEOUT/CANCELLED).",
		}, []string{"status"}),

		AgentStepsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_agent_steps_total",
			Help: "Total Agent state machine steps executed by step_type.",
		}, []string{"step_type"}),

		AgentToolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "aethergate_agent_tool_duration_seconds",
			Help:    "Latency distribution of Agent tool executions by tool name.",
			Buckets: []float64{0.005, 0.02, 0.05, 0.1, 0.25, 0.5, 1, 3, 10},
		}, []string{"tool"}),

		WorkerTasksProcessed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aethergate_worker_tasks_total",
			Help: "Total async queue tasks processed by task type and outcome (ok/retry/dlq).",
		}, []string{"type", "outcome"}),
	}

	reg.MustRegister(
		m.HTTPRequestsTotal,
		m.HTTPRequestDuration,
		m.LLMTTFTSeconds,
		m.LLMTokensTotal,
		m.LLMCostMicroUSD,
		m.LLMFallbacksTotal,
		m.LLMClientCancels,
		m.RateLimitRejects,
		m.ActiveStreams,
		m.BillingQueueDepth,
		m.BillingFlushedTotal,
		m.BillingDroppedTotal,
		m.RAGIngestTotal,
		m.RAGChunksCreated,
		m.RAGSearchDuration,
		m.AgentRunsTotal,
		m.AgentStepsTotal,
		m.AgentToolDuration,
		m.WorkerTasksProcessed,
	)

	return m
}
