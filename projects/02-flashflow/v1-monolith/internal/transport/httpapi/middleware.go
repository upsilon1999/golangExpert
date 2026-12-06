package httpapi

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
)

const authClaimsContextKey = "auth_claims"

// RequestIDMiddleware 透传或生成全局唯一的 X-Request-ID，串联日志与客户端报错。
func RequestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := strings.TrimSpace(c.GetHeader("X-Request-ID"))
		if reqID == "" {
			reqID = uuid.NewString()
		}
		c.Set(requestIDContextKey, reqID)
		c.Header("X-Request-ID", reqID)
		c.Next()
	}
}

// StructuredLoggerMiddleware 输出结构化 slog 访问日志（跳过高频 Prometheus /metrics 抓取噪声）。
func StructuredLoggerMiddleware(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		path := c.FullPath()
		if path == "" {
			path = c.Request.URL.Path
		}
		if path == "/metrics" || path == "/healthz" {
			return
		}

		status := c.Writer.Status()
		attrs := []any{
			"request_id", getRequestID(c),
			"method", c.Request.Method,
			"path", path,
			"status", status,
			"latency_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, "errors", c.Errors.String())
		}

		switch {
		case status >= 500:
			logger.Error("http_request", attrs...)
		case status >= 400:
			logger.Warn("http_request", attrs...)
		default:
			logger.Info("http_request", attrs...)
		}
	}
}

// RecoveryMiddleware 捕获任意业务 panic，打印堆栈并返回统一 500 JSON 信封，防止单个请求打挂整个进程。
func RecoveryMiddleware(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("http_panic_recovered",
					"request_id", getRequestID(c),
					"path", c.Request.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				respondError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
				c.Abort()
			}
		}()
		c.Next()
	}
}

// PrometheusMiddleware 采集标准 RED（Rate / Errors / Duration）指标与在途请求水位。
func PrometheusMiddleware(m *metrics.Metrics) gin.HandlerFunc {
	return func(c *gin.Context) {
		if m == nil || c.Request.URL.Path == "/metrics" {
			c.Next()
			return
		}
		m.HTTPInFlight.Inc()
		start := time.Now()
		defer func() {
			m.HTTPInFlight.Dec()
			m.ObserveHTTP(c.Request.Method, c.FullPath(), c.Writer.Status(), time.Since(start))
		}()
		c.Next()
	}
}

// CORSMiddleware 严格按白名单放行跨域来源（严禁反射任意 Origin 搭配 Allow-Credentials: true）。
func CORSMiddleware(allowedOrigins []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && slices.Contains(allowedOrigins, origin) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Idempotency-Key, X-Request-ID")
			c.Header("Access-Control-Max-Age", "600")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// AuthMiddleware 校验 Bearer Access Token 并注入身份 Claims 到当前请求上下文。
func AuthMiddleware(tokenMgr *auth.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		rawHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if rawHeader == "" {
			handleDomainError(c, domain.ErrUnauthorized)
			c.Abort()
			return
		}
		parts := strings.SplitN(rawHeader, " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
			handleDomainError(c, domain.ErrTokenInvalid)
			c.Abort()
			return
		}

		claims, err := tokenMgr.VerifyAccess(c.Request.Context(), strings.TrimSpace(parts[1]))
		if err != nil {
			handleDomainError(c, err)
			c.Abort()
			return
		}
		c.Set(authClaimsContextKey, claims)
		c.Next()
	}
}

// RequireRole RBAC 角色授权中间件：已认证用户若角色不匹配返回 403 Forbidden（区分于未认证 401）。
func RequireRole(allowedRoles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		claims, ok := currentClaims(c)
		if !ok {
			handleDomainError(c, domain.ErrUnauthorized)
			c.Abort()
			return
		}
		if !slices.Contains(allowedRoles, claims.Role) {
			handleDomainError(c, domain.ErrForbidden)
			c.Abort()
			return
		}
		c.Next()
	}
}

func currentClaims(c *gin.Context) (*auth.Claims, bool) {
	v, ok := c.Get(authClaimsContextKey)
	if !ok {
		return nil, false
	}
	claims, ok := v.(*auth.Claims)
	return claims, ok && claims != nil
}
