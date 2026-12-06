package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// RouterDeps 汇总装配路由所需的显式依赖。
type RouterDeps struct {
	Logger         *slog.Logger
	ProductHandler *ProductHandler
	AdminAPIKey    string
	ProductionMode bool
}

// NewRouter 构造并配置生产级 *gin.Engine（它实现了标准库 http.Handler 接口！）。
func NewRouter(deps RouterDeps) *gin.Engine {
	if deps.ProductionMode {
		gin.SetMode(gin.ReleaseMode)
	}

	// 生产铁律：使用 gin.New() 而不是 gin.Default()！
	// gin.Default() 会绑定默认文本 Logger 和默认 Recovery，无法对接我们的 slog JSON 日志与统一错误信封。
	r := gin.New()

	// 全局中间件按洋葱从外到内挂载：
	// RequestID -> SlogAccessLog -> Recovery -> ErrorMapper
	r.Use(
		RequestIDMiddleware(),
		SlogAccessLogMiddleware(deps.Logger),
		RecoveryMiddleware(deps.Logger),
		ErrorMapperMiddleware(deps.Logger),
	)

	r.GET("/healthz", func(c *gin.Context) {
		WriteOK(c, http.StatusOK, gin.H{"status": "ok"})
	})

	// 路由分组（Route Group）：天然支持按前缀批量挂载鉴权/限流中间件
	v1 := r.Group("/api/v1")
	{
		products := v1.Group("/products")
		{
			products.GET("", deps.ProductHandler.List)
			products.GET("/:id", deps.ProductHandler.GetByID)

			// 写接口演示按分组单独挂载鉴权中间件
			protected := products.Group("", DemoAPIKeyAuthMiddleware(deps.AdminAPIKey))
			protected.POST("", deps.ProductHandler.Create)
		}
	}

	return r
}
