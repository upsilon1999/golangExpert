package httptransport

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golangExpert/aethergate/internal/agent"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/rag"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/trace"
)

// RouterDeps 聚合装配 Gin 路由器所需的全部依赖（显式手动依赖注入）。
type RouterDeps struct {
	TenantRepo  domain.TenantRepository
	UsageRepo   domain.UsageRepository
	Engine      *gateway.Engine
	RAGService  *rag.Service
	AgentEngine *agent.Engine
	TaskQueue   domain.TaskQueue
	Metrics     *telemetry.Metrics
	Logger      *slog.Logger
	AdminKey    string
	StoreMode   string
	ReadyCheck  func(ctx context.Context) error
}

// NewRouter 创建生产级 Gin 引擎（禁用默认彩色 Logger，统一接入 slog + Prometheus + OTel）。
func NewRouter(deps RouterDeps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(requestIDMiddleware())
	r.Use(observabilityMiddleware(deps.Metrics, deps.Logger))

	// 1. 探针与 Prometheus 监控端点（严格对齐 infra/prometheus/prometheus.yml 的 :8083/metrics）
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":     "ok",
			"service":    "aethergate-server",
			"store_mode": deps.StoreMode,
		})
	})

	r.GET("/readyz", func(c *gin.Context) {
		if deps.ReadyCheck != nil {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
			defer cancel()
			if err := deps.ReadyCheck(ctx); err != nil {
				c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready", "error": err.Error()})
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready", "store_mode": deps.StoreMode})
	})

	if deps.Metrics != nil {
		r.GET("/metrics", gin.WrapH(promhttp.HandlerFor(deps.Metrics.Registry, promhttp.HandlerOpts{})))
	}

	// 2. OpenAI 兼容网关数据面（需租户 API Key 鉴权）
	openaiH := NewOpenAIHandler(deps.Engine, deps.UsageRepo)
	v1 := r.Group("/v1", APIKeyAuth(deps.TenantRepo))
	{
		v1.POST("/chat/completions", openaiH.ChatCompletions)
		v1.POST("/embeddings", openaiH.Embeddings)
		v1.GET("/models", openaiH.ListModels)
		v1.GET("/usage/summary", openaiH.SelfUsageSummary)
		v1.GET("/usage/records", openaiH.SelfUsageRecords)
	}

	// 3. 平台控制面与运维管理接口（需 Admin Key 鉴权）
	adminH := NewAdminHandler(deps.TenantRepo, deps.UsageRepo, deps.Engine.Router())
	admin := r.Group("/api/v1/admin", AdminKeyAuth(deps.AdminKey))
	{
		admin.GET("/tenants", adminH.ListTenants)
		admin.POST("/tenants", adminH.CreateTenant)
		admin.PATCH("/tenants/:id/quota", adminH.UpdateTenantQuota)

		admin.GET("/api-keys", adminH.ListAPIKeys)
		admin.POST("/api-keys", adminH.CreateAPIKey)
		admin.PATCH("/api-keys/:id/status", adminH.SetAPIKeyStatus)

		admin.GET("/providers", adminH.ListProviders)
		admin.POST("/providers/reset-cooldown", adminH.ResetProviderCooldowns)

		admin.GET("/usage", adminH.ListUsage)
		admin.GET("/usage/summary", adminH.UsageSummary)
	}

	// 4. 阶段 B：企业级 RAG 知识库 + Agent 异步工作流数据面（租户 API Key 强隔离）
	if deps.RAGService != nil && deps.AgentEngine != nil {
		raH := NewRAGAgentHandler(deps.RAGService, deps.AgentEngine, deps.TaskQueue)
		apiV1 := r.Group("/api/v1", APIKeyAuth(deps.TenantRepo))
		{
			apiV1.POST("/rag/documents", raH.UploadDocument)
			apiV1.GET("/rag/documents", raH.ListDocuments)
			apiV1.GET("/rag/documents/:id", raH.GetDocument)
			apiV1.POST("/rag/search", raH.HybridSearch)

			apiV1.POST("/agent/runs", raH.SubmitRun)
			apiV1.GET("/agent/runs", raH.ListRuns)
			apiV1.GET("/agent/runs/:id", raH.GetRun)
			apiV1.POST("/agent/runs/:id/cancel", raH.CancelRun)
			apiV1.GET("/agent/runs/:id/events", raH.StreamRunEvents)
			apiV1.GET("/agent/tickets", raH.ListTickets)
		}
		admin.GET("/queue/stats", raH.QueueStats)
	}

	return r
}

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader("X-Request-ID")
		if reqID == "" {
			reqID = "req-" + uuid.NewString()
			c.Request.Header.Set("X-Request-ID", reqID)
		}
		c.Header("X-Request-ID", reqID)
		c.Next()
	}
}

func observabilityMiddleware(metrics *telemetry.Metrics, log *slog.Logger) gin.HandlerFunc {
	if log == nil {
		log = slog.Default()
	}
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		dur := time.Since(start)
		routePath := c.FullPath()
		if routePath == "" {
			routePath = c.Request.URL.Path
		}
		status := c.Writer.Status()

		if metrics != nil && routePath != "/metrics" {
			metrics.HTTPRequestsTotal.WithLabelValues(c.Request.Method, routePath, strconv.Itoa(status)).Inc()
			metrics.HTTPRequestDuration.WithLabelValues(c.Request.Method, routePath).Observe(dur.Seconds())
		}

		if routePath == "/healthz" || routePath == "/metrics" {
			return
		}

		traceID := ""
		if sc := trace.SpanContextFromContext(c.Request.Context()); sc.HasTraceID() {
			traceID = sc.TraceID().String()
		}

		log.Info("http_request",
			"request_id", c.GetHeader("X-Request-ID"),
			"trace_id", traceID,
			"method", c.Request.Method,
			"path", routePath,
			"status", status,
			"latency_ms", dur.Milliseconds(),
			"provider", c.Writer.Header().Get("X-AetherGate-Provider"),
			"fallback", c.Writer.Header().Get("X-AetherGate-Fallback"),
		)
	}
}
