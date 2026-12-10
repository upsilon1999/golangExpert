package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"example.com/flashflow-v2/internal/auth"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/metrics"
	"example.com/flashflow-v2/internal/resilience"
)

type ReadinessChecker func(ctx context.Context) error

type RouterDeps struct {
	Logger         *slog.Logger
	Metrics        *metrics.Metrics
	TokenManager   *auth.Manager
	SeckillLimiter *resilience.TokenBucketLimiter
	AuthUseCase    AuthUseCase
	ProductUseCase ProductUseCase
	OrderUseCase   OrderUseCase
	CORSOrigins    []string
	ReadyCheck     ReadinessChecker
}

// NewRouter 装配 FlashFlow V2 Order API 路由树（监听 :8082，Prometheus 暴露 /metrics）。
func NewRouter(deps RouterDeps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)

	r := gin.New()
	r.Use(
		RequestIDMiddleware(),
		TracingMiddleware(),
		RecoveryMiddleware(deps.Logger),
		PrometheusMiddleware(deps.Metrics),
		StructuredLoggerMiddleware(deps.Logger),
		CORSMiddleware(deps.CORSOrigins),
	)

	// 1. 运维探针与 Prometheus /metrics（对齐 infra/prometheus/prometheus.yml host.docker.internal:8082/metrics）
	r.GET("/healthz", func(c *gin.Context) {
		respondOK(c, gin.H{"status": "alive", "service": "flashflow-v2-order-api"})
	})

	r.GET("/readyz", func(c *gin.Context) {
		if deps.ReadyCheck != nil {
			checkCtx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
			defer cancel()
			if err := deps.ReadyCheck(checkCtx); err != nil {
				respondError(c, http.StatusServiceUnavailable, "NOT_READY", err.Error())
				return
			}
		}
		respondOK(c, gin.H{"status": "ready", "service": "flashflow-v2-order-api"})
	})

	if deps.Metrics != nil {
		r.GET("/metrics", gin.WrapH(promhttp.HandlerFor(deps.Metrics.Registry, promhttp.HandlerOpts{})))
	}

	authH := NewAuthHandler(deps.AuthUseCase)
	prodH := NewProductHandler(deps.ProductUseCase)
	orderH := NewOrderHandler(deps.OrderUseCase)

	// 2. 公开 API
	v1 := r.Group("/api/v1")
	{
		authGroup := v1.Group("/auth")
		{
			authGroup.POST("/register", authH.Register)
			authGroup.POST("/login", authH.Login)
			authGroup.POST("/refresh", authH.Refresh)
		}
		v1.GET("/products", prodH.List)
		v1.GET("/products/:id", prodH.GetByID)
	}

	// 3. 登录态 API（秒杀下单入口挂接令牌桶限流保护）
	authed := v1.Group("")
	authed.Use(AuthMiddleware(deps.TokenManager))
	{
		authed.POST("/auth/logout", authH.Logout)
		authed.GET("/auth/me", authH.Me)

		authed.POST("/orders/seckill", RateLimitMiddleware(deps.SeckillLimiter, deps.Metrics), orderH.PlaceSeckill)
		authed.GET("/orders", orderH.ListMyOrders)
		authed.GET("/orders/:id", orderH.GetByID)
	}

	// 4. 管理员 RBAC API
	admin := authed.Group("/admin")
	admin.Use(RequireRole(domain.RoleAdmin))
	{
		admin.POST("/products", prodH.Create)
		admin.POST("/products/:id/reset-stock", prodH.ResetStock)
		admin.GET("/products/:id/stats", prodH.Stats)
	}

	return r
}
