package domain

import "errors"

// 领域层哨兵错误（Sentinel Errors）：
// 严格遵循 Clean Architecture——领域层绝对不 import gin、pgx、grpc 或 franz-go。
var (
	ErrInvalidInput        = errors.New("invalid input")
	ErrUnauthorized        = errors.New("unauthorized")
	ErrForbidden           = errors.New("forbidden")
	ErrEmailAlreadyExists  = errors.New("email already registered")
	ErrInvalidCredentials  = errors.New("invalid email or password")
	ErrTokenInvalid        = errors.New("invalid or expired token")
	ErrTokenRevoked        = errors.New("token has been revoked")
	ErrRefreshReused       = errors.New("refresh token already used or revoked")
	ErrProductNotFound     = errors.New("product not found")
	ErrDuplicateSKU        = errors.New("product sku already exists")
	ErrOrderNotFound       = errors.New("order not found")
	ErrInsufficientStock   = errors.New("insufficient stock")
	ErrDuplicateRequest    = errors.New("duplicate idempotent request")
	ErrRateLimited         = errors.New("too many requests, rate limit exceeded")
	ErrCircuitOpen         = errors.New("downstream dependency circuit breaker is open")
	ErrServiceOverloaded   = errors.New("service overloaded or dependency timeout")
	ErrInventoryRPCFailed  = errors.New("inventory rpc call failed")
)
