package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
)

// ReadinessChecker 用于 /readyz 探针检测 PostgreSQL 与 Redis 依赖就绪状态。
type ReadinessChecker func(ctx context.Context) error

// RouterDeps 聚合 HTTP 层所需的全部显式依赖（手动 DI，无反射黑盒）。
type RouterDeps struct {
	Logger        *slog.Logger
	Metrics       *metrics.Metrics
	TokenManager  *auth.Manager
	AuthUseCase   AuthUseCase
	ProductUseCase ProductUseCase
	OrderUseCase  OrderUseCase
	CORSOrigins   []string
	ReadyCheck    ReadinessChecker
}

// NewRouter 装配生产级 Gin 引擎（显式 gin.New() 替代自带不规范日志的 gin.Default()）。
func NewRouter(deps RouterDeps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)

	r := gin.New()
	r.Use(
		RequestIDMiddleware(),
		RecoveryMiddleware(deps.Logger),
		PrometheusMiddleware(deps.Metrics),
		StructuredLoggerMiddleware(deps.Logger),
		CORSMiddleware(deps.CORSOrigins),
	)

	// 1. 运维与可观测性端点（对齐 infra/prometheus/prometheus.yml 的 host.docker.internal:8081/metrics）
	r.GET("/healthz", func(c *gin.Context) {
		respondOK(c, gin.H{"status": "alive", "service": "flashflow-v1"})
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
		respondOK(c, gin.H{"status": "ready", "service": "flashflow-v1"})
	})

	if deps.Metrics != nil {
		r.GET("/metrics", gin.WrapH(promhttp.HandlerFor(deps.Metrics.Registry, promhttp.HandlerOpts{})))
	}

	authH := NewAuthHandler(deps.AuthUseCase)
	prodH := NewProductHandler(deps.ProductUseCase)
	orderH := NewOrderHandler(deps.OrderUseCase)

	// 2. 公开 API（认证入口与商品浏览）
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

	// 3. 登录态 API（需携带有效且未吊销的 Access Token）
	authed := v1.Group("")
	authed.Use(AuthMiddleware(deps.TokenManager))
	{
		authed.POST("/auth/logout", authH.Logout)
		authed.GET("/auth/me", authH.Me)

		authed.POST("/orders/seckill", orderH.PlaceSeckill)
		authed.GET("/orders", orderH.ListMyOrders)
		authed.GET("/orders/:id", orderH.GetByID)
	}

	// 4. 管理员 RBAC API（仅 role == "admin" 可访问，普通用户返回 403 Forbidden）
	admin := authed.Group("/admin")
	admin.Use(RequireRole(domain.RoleAdmin))
	{
		admin.POST("/products", prodH.Create)
		admin.POST("/products/:id/reset-stock", prodH.ResetStock)
		admin.GET("/products/:id/stats", prodH.Stats)
	}

	return r
}
