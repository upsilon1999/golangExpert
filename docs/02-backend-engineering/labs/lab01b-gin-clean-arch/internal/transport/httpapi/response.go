package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"

	"example.com/lab01b-gin-clean-arch/internal/domain"
)

// Envelope 是全站统一的 API 响应信封：
// 无论成功还是失败，前端拿到的 JSON 结构永远一致，且必定携带可排障的 request_id。
type Envelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Data      any    `json:"data,omitempty"`
}

func WriteOK(c *gin.Context, status int, data any) {
	c.JSON(status, Envelope{
		Code:      "OK",
		Message:   "success",
		RequestID: RequestIDFromGin(c),
		Data:      data,
	})
}

// mapErrorToHTTP 将领域层错误或参数校验错误统一映射为 (HTTP状态码, 业务错误码, 安全提示文案)。
// 生产安全底线：未知的内部错误（如 DB 断连）绝不能把 err.Error() 原文直接吐给前端！
func mapErrorToHTTP(err error) (int, string, string) {
	// 1. 优先识别 Gin validator 参数校验错误，翻译成前端能直接看懂的字段提示
	var valErrs validator.ValidationErrors
	if errors.As(err, &valErrs) {
		msgs := make([]string, 0, len(valErrs))
		for _, fe := range valErrs {
			msgs = append(msgs, formatFieldError(fe))
		}
		return http.StatusBadRequest, "VALIDATION_FAILED", strings.Join(msgs, "; ")
	}

	// 2. 识别领域层显式构造的 *domain.AppError
	var appErr *domain.AppError
	if errors.As(err, &appErr) {
		switch {
		case errors.Is(appErr, domain.ErrInvalidInput):
			return http.StatusBadRequest, appErr.Code, appErr.Message
		case errors.Is(appErr, domain.ErrNotFound):
			return http.StatusNotFound, appErr.Code, appErr.Message
		case errors.Is(appErr, domain.ErrConflict):
			return http.StatusConflict, appErr.Code, appErr.Message
		}
	}

	// 3. 兜底匹配纯哨兵错误
	switch {
	case errors.Is(err, domain.ErrInvalidInput):
		return http.StatusBadRequest, "INVALID_INPUT", "invalid request parameters"
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, "NOT_FOUND", "resource not found"
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict, "CONFLICT", "resource conflict"
	default:
		// 未知内部错误：一律对外返回脱敏 500，真实详情留在服务端 slog 日志中！
		return http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error"
	}
}

func formatFieldError(fe validator.FieldError) string {
	field := strings.ToLower(fe.Field())
	switch fe.Tag() {
	case "required":
		return fmt.Sprintf("field '%s' is required", field)
	case "gt":
		return fmt.Sprintf("field '%s' must be greater than %s", field, fe.Param())
	case "gte":
		return fmt.Sprintf("field '%s' must be >= %s", field, fe.Param())
	case "min":
		return fmt.Sprintf("field '%s' length must be >= %s", field, fe.Param())
	case "max":
		return fmt.Sprintf("field '%s' length must be <= %s", field, fe.Param())
	default:
		return fmt.Sprintf("field '%s' failed rule '%s'", field, fe.Tag())
	}
}
