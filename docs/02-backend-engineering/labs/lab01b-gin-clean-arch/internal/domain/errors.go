package domain

import (
	"errors"
	"fmt"
)

// 标准领域哨兵错误（Sentinel Errors）：
// 注意：Domain 层绝对不出现 http.StatusNotFound 或任何 Gin/HTTP 概念！
// 业务错误只表达“业务事实”，至于映射成 HTTP 404 还是 gRPC NotFound，是上层 Transport 的职责。
var (
	ErrNotFound     = errors.New("resource not found")
	ErrConflict     = errors.New("resource already exists")
	ErrInvalidInput = errors.New("invalid input")
)

// AppError 携带业务错误码、可读提示与底层哨兵根因（支持 errors.Is 穿透检查）。
type AppError struct {
	Code    string // 面向前端/调用方的稳定业务错误码，如 PRODUCT_NOT_FOUND
	Message string // 安全可对外展示的错误描述（绝不泄露 SQL/内部堆栈）
	Err     error  // 底层领域哨兵错误，如 ErrNotFound / ErrConflict
}

func (e *AppError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s (%v)", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap 让 errors.Is(err, domain.ErrNotFound) 能够沿着包装链精准命中！
func (e *AppError) Unwrap() error {
	return e.Err
}

func NewNotFoundError(code, msg string) *AppError {
	return &AppError{Code: code, Message: msg, Err: ErrNotFound}
}

func NewConflictError(code, msg string) *AppError {
	return &AppError{Code: code, Message: msg, Err: ErrConflict}
}

func NewInvalidInputError(code, msg string) *AppError {
	return &AppError{Code: code, Message: msg, Err: ErrInvalidInput}
}
