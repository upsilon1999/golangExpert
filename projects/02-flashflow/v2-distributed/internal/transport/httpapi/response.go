package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/telemetry"
)

type apiEnvelope struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
	TraceID   string `json:"trace_id,omitempty"`
	Data      any    `json:"data,omitempty"`
}

func respondOK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, apiEnvelope{
		Code:      "OK",
		Message:   "success",
		RequestID: getRequestID(c),
		TraceID:   telemetry.TraceIDFromContext(c.Request.Context()),
		Data:      data,
	})
}

func respondCreated(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, apiEnvelope{
		Code:      "CREATED",
		Message:   "created",
		RequestID: getRequestID(c),
		TraceID:   telemetry.TraceIDFromContext(c.Request.Context()),
		Data:      data,
	})
}

func respondAccepted(c *gin.Context, data any) {
	c.JSON(http.StatusAccepted, apiEnvelope{
		Code:      "ACCEPTED",
		Message:   "order accepted for asynchronous fulfillment",
		RequestID: getRequestID(c),
		TraceID:   telemetry.TraceIDFromContext(c.Request.Context()),
		Data:      data,
	})
}

func respondError(c *gin.Context, httpStatus int, code, message string) {
	c.JSON(httpStatus, apiEnvelope{
		Code:      code,
		Message:   message,
		RequestID: getRequestID(c),
		TraceID:   telemetry.TraceIDFromContext(c.Request.Context()),
	})
}

func handleDomainError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidInput):
		respondError(c, http.StatusBadRequest, "INVALID_INPUT", err.Error())
	case errors.Is(err, domain.ErrUnauthorized), errors.Is(err, domain.ErrInvalidCredentials),
		errors.Is(err, domain.ErrTokenInvalid), errors.Is(err, domain.ErrTokenRevoked),
		errors.Is(err, domain.ErrRefreshReused):
		respondError(c, http.StatusUnauthorized, "UNAUTHORIZED", err.Error())
	case errors.Is(err, domain.ErrForbidden):
		respondError(c, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, domain.ErrProductNotFound), errors.Is(err, domain.ErrOrderNotFound):
		respondError(c, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrEmailAlreadyExists), errors.Is(err, domain.ErrDuplicateSKU):
		respondError(c, http.StatusConflict, "ALREADY_EXISTS", err.Error())
	case errors.Is(err, domain.ErrInsufficientStock):
		respondError(c, http.StatusConflict, "OUT_OF_STOCK", "product out of stock")
	case errors.Is(err, domain.ErrDuplicateRequest):
		respondError(c, http.StatusConflict, "DUPLICATE_REQUEST", "request already processed")
	case errors.Is(err, domain.ErrRateLimited):
		respondError(c, http.StatusTooManyRequests, "RATE_LIMITED", "too many requests, please retry later")
	case errors.Is(err, domain.ErrCircuitOpen), errors.Is(err, domain.ErrServiceOverloaded):
		respondError(c, http.StatusServiceUnavailable, "SERVICE_OVERLOADED", err.Error())
	default:
		respondError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
}
