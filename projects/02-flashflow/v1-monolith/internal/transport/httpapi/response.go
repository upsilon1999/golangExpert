package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v1/internal/domain"
)

const requestIDContextKey = "request_id"

// Envelope 统一 API 响应信封，所有成功与失败响应保持一致结构，降低前端与脚本解析心智负担。
type Envelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
	Data      any    `json:"data,omitempty"`
}

func getRequestID(c *gin.Context) string {
	if v, ok := c.Get(requestIDContextKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func respondOK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, Envelope{
		Code:      "OK",
		Message:   "ok",
		RequestID: getRequestID(c),
		Data:      data,
	})
}

func respondCreated(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, Envelope{
		Code:      "OK",
		Message:   "created",
		RequestID: getRequestID(c),
		Data:      data,
	})
}

func respondError(c *gin.Context, status int, code, message string) {
	c.JSON(status, Envelope{
		Code:      code,
		Message:   message,
		RequestID: getRequestID(c),
	})
}

// handleDomainError 集中将领域哨兵错误映射为 HTTP 状态码与业务错误码。
// 安全底线：对未识别的 500 内部错误只返回泛化提示，绝不把数据库 SQL 或堆栈直接暴露给客户端！
func handleDomainError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidInput):
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
	case errors.Is(err, domain.ErrUnauthorized):
		respondError(c, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
	case errors.Is(err, domain.ErrInvalidCredentials):
		respondError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid email or password")
	case errors.Is(err, domain.ErrTokenInvalid):
		respondError(c, http.StatusUnauthorized, "TOKEN_INVALID", "invalid or expired token")
	case errors.Is(err, domain.ErrTokenRevoked):
		respondError(c, http.StatusUnauthorized, "TOKEN_REVOKED", "token has been revoked")
	case errors.Is(err, domain.ErrRefreshReused):
		respondError(c, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED", "refresh token already used or revoked")
	case errors.Is(err, domain.ErrForbidden):
		respondError(c, http.StatusForbidden, "FORBIDDEN", "insufficient permissions")
	case errors.Is(err, domain.ErrLabModeDisabled):
		respondError(c, http.StatusForbidden, "LAB_MODE_DISABLED", "experimental seckill modes are disabled")
	case errors.Is(err, domain.ErrProductNotFound):
		respondError(c, http.StatusNotFound, "PRODUCT_NOT_FOUND", "product not found")
	case errors.Is(err, domain.ErrOrderNotFound):
		respondError(c, http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
	case errors.Is(err, domain.ErrEmailAlreadyExists):
		respondError(c, http.StatusConflict, "EMAIL_EXISTS", "email already registered")
	case errors.Is(err, domain.ErrDuplicateSKU):
		respondError(c, http.StatusConflict, "DUPLICATE_SKU", "product sku already exists")
	case errors.Is(err, domain.ErrInsufficientStock):
		respondError(c, http.StatusConflict, "OUT_OF_STOCK", "insufficient stock")
	case errors.Is(err, domain.ErrConcurrencyConflict):
		respondError(c, http.StatusConflict, "CONCURRENCY_CONFLICT", "concurrent update conflict, please retry")
	case errors.Is(err, domain.ErrDBTimeoutOrPoolFull):
		respondError(c, http.StatusServiceUnavailable, "DB_OVERLOADED", "database busy or connection pool exhausted")
	default:
		_ = c.Error(err)
		respondError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
}
