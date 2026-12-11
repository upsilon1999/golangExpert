package telemetry

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics 封装 AetherGate 全部 Prometheus 业务与网关观测指标（挂在独立 Registry，便于单元测试零冲突）。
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
