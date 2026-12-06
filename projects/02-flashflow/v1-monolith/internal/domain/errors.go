package domain

import "errors"

// 领域层哨兵错误（Sentinel Errors）：
// 严格遵循 Clean Architecture——领域层绝对不 import gin、pgx 或 net/http，
// 只表达“业务上发生了什么错误”；由 transport/httpapi 统一映射为 HTTP 状态码与错误码。
var (
	ErrInvalidInput         = errors.New("invalid input")
	ErrUnauthorized         = errors.New("unauthorized")
	ErrForbidden            = errors.New("forbidden")
	ErrEmailAlreadyExists   = errors.New("email already registered")
	ErrInvalidCredentials   = errors.New("invalid email or password")
	ErrTokenInvalid         = errors.New("invalid or expired token")
	ErrTokenRevoked         = errors.New("token has been revoked")
	ErrRefreshReused        = errors.New("refresh token already used or revoked")
	ErrProductNotFound      = errors.New("product not found")
	ErrDuplicateSKU         = errors.New("product sku already exists")
	ErrOrderNotFound        = errors.New("order not found")
	ErrInsufficientStock    = errors.New("insufficient stock")
	ErrConcurrencyConflict  = errors.New("concurrent update conflict, please retry")
	ErrLabModeDisabled      = errors.New("lab mode is disabled in current environment")
	ErrDBTimeoutOrPoolFull  = errors.New("database timeout or connection pool exhausted")
)
