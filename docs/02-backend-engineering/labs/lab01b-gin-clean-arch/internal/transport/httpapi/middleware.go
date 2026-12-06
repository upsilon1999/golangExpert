package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"
)

const ginRequestIDKey = "request_id"

// RequestIDFromGin 从 Gin 上下文读取当前请求的追踪 ID。
func RequestIDFromGin(c *gin.Context) string {
	if v, ok := c.Get(ginRequestIDKey); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "unknown"
}

// RequestIDMiddleware 透传或生成 X-Request-ID，并写入 Gin Context 与响应头。
func RequestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader("X-Request-ID")
		if reqID == "" {
			var b [8]byte
			if _, err := rand.Read(b[:]); err != nil {
				reqID = fmt.Sprintf("req-%d", time.Now().UnixNano())
			} else {
				reqID = "req-" + hex.EncodeToString(b[:])
			}
		}
		c.Set(ginRequestIDKey, reqID)
		c.Header("X-Request-ID", reqID)
		c.Next()
	}
}

// SlogAccessLogMiddleware 使用 Go 标准库 log/slog 输出生产级结构化 JSON 访问日志。
func SlogAccessLogMiddleware(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		attrs := []any{
			slog.String("request_id", RequestIDFromGin(c)),
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.String("route", c.FullPath()), // 路由模板如 /api/v1/products/:id，避免高基数指标爆炸！
			slog.Int("status", status),
			slog.Int("bytes", c.Writer.Size()),
			slog.Float64("latency_ms", float64(time.Since(start).Microseconds())/1000.0),
			slog.String("client_ip", c.ClientIP()),
		}

		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.String("error", c.Errors.Last().Error()))
		}

		switch {
		case status >= http.StatusInternalServerError:
			logger.Error("http_request", attrs...)
		case status >= http.StatusBadRequest:
			logger.Warn("http_request", attrs...)
		default:
			logger.Info("http_request", attrs...)
		}
	}
}

// RecoveryMiddleware 兜底捕获未处理 panic，打印完整堆栈并返回统一 JSON 500 信封。
func RecoveryMiddleware(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("gin_panic_recovered",
					slog.String("request_id", RequestIDFromGin(c)),
					slog.String("path", c.Request.URL.Path),
					slog.Any("panic", rec),
					slog.String("stack", string(debug.Stack())),
				)
				c.AbortWithStatusJSON(http.StatusInternalServerError, Envelope{
					Code:      "INTERNAL_ERROR",
					Message:   "internal server error",
					RequestID: RequestIDFromGin(c),
				})
			}
		}()
		c.Next()
	}
}

// ErrorMapperMiddleware 统一错误处理中间件：
// Handler 只需通过 _ = c.Error(err) 把领域错误挂载到 Gin Context 后 return，
// 本中间件在洋葱回程时统一把 error 映射成标准 HTTP 状态码与 Envelope JSON，
// 彻底消灭 Handler 里满屏重复的 if errors.Is(...) { c.JSON(...) }！
func ErrorMapperMiddleware(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		if len(c.Errors) == 0 || c.Writer.Written() {
			return
		}

		lastErr := c.Errors.Last().Err
		status, code, msg := mapErrorToHTTP(lastErr)
		if status >= http.StatusInternalServerError {
			logger.Error("unhandled_request_error",
				slog.String("request_id", RequestIDFromGin(c)),
				slog.String("error", lastErr.Error()),
			)
		}

		c.JSON(status, Envelope{
			Code:      code,
			Message:   msg,
			RequestID: RequestIDFromGin(c),
		})
	}
}

// DemoAPIKeyAuthMiddleware 演示正确使用 c.AbortWithStatusJSON + return 的鉴权中间件。
// 高频血坑：c.Abort() 只会阻止“后续中间件和 Handler”执行，绝不会终止“当前函数”剩余语句！
// 所以调用 c.Abort() / c.AbortWithStatusJSON() 后必须立刻跟一行 return！
func DemoAPIKeyAuthMiddleware(expectedKey string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if expectedKey == "" {
			c.Next()
			return
		}
		if c.GetHeader("X-API-Key") != expectedKey {
			c.AbortWithStatusJSON(http.StatusUnauthorized, Envelope{
				Code:      "UNAUTHORIZED",
				Message:   "missing or invalid X-API-Key",
				RequestID: RequestIDFromGin(c),
			})
			return // 关键！绝不可漏写 return！
		}
		c.Next()
	}
}
