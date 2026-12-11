package domain

import "errors"

// 纯领域哨兵错误（Sentinel Errors）：
// Clean Architecture 红线：严禁将 gorm.ErrRecordNotFound、*pgconn.PgError 或 redis.Nil
// 直接泄漏到 Service / Gateway / HTTP Transport 层！所有持久层实现必须将底层错误翻译为以下领域错误。
var (
	ErrNotFound          = errors.New("resource not found")
	ErrConflict          = errors.New("resource already exists")
	ErrUnauthorized      = errors.New("invalid or missing api key")
	ErrForbidden         = errors.New("tenant or api key is disabled or expired")
	ErrQuotaExceeded     = errors.New("rate limit exceeded (RPM or TPM)")
	ErrInvalidArgument   = errors.New("invalid argument")
	ErrNoUpstream        = errors.New("no healthy upstream provider available")
	ErrUpstreamFailed    = errors.New("all upstream providers failed")
	ErrClientCanceled    = errors.New("client disconnected before completion")
	ErrOptimisticLock    = errors.New("optimistic lock conflict: resource modified concurrently")
	ErrRunCancelled      = errors.New("agent run was cancelled by user")
	ErrBudgetExceeded    = errors.New("agent execution budget or step limit exceeded")
)
