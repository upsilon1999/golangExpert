package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
)

// ==================== 03b：务实泛型工具函数 ====================

func Filter[T any](items []T, keep func(T) bool) []T {
	out := make([]T, 0)
	for _, item := range items {
		if keep(item) {
			out = append(out, item)
		}
	}
	return out
}

func MapSlice[T, U any](items []T, transform func(T) U) []U {
	out := make([]U, 0, len(items))
	for _, item := range items {
		out = append(out, transform(item))
	}
	return out
}

func Unique[T comparable](items []T) []T {
	seen := make(map[T]struct{}, len(items))
	out := make([]T, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// Number 使用 ~ 近似约束，既支持原生数字，也支持自定义业务数字类型（如 Cents）
type Number interface {
	~int | ~int64 | ~float64
}

type Cents int64

func SumNumbers[T Number](nums []T) T {
	var total T
	for _, n := range nums {
		total += n
	}
	return total
}

func MaxOf[T cmp.Ordered](items []T) (T, bool) {
	var zero T
	if len(items) == 0 {
		return zero, false
	}
	best := items[0]
	for _, v := range items[1:] {
		if v > best {
			best = v
		}
	}
	return best, true
}

func Ptr[T any](v T) *T {
	return &v
}

// ==================== 04：分层错误链与 panic/recover 边界 ====================

var (
	ErrNotFound     = errors.New("record not found")
	ErrOutOfStock   = errors.New("insufficient stock")
	ErrInvalidEmail = errors.New("invalid email")
	ErrShortName    = errors.New("name too short")
)

type AppError struct {
	Code       string
	HTTPStatus int
	Message    string
	Cause      error
}

func (e *AppError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("[%s] %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// Unwrap 允许 errors.Is / errors.As 穿透 AppError 继续检查底层根因
func (e *AppError) Unwrap() error {
	return e.Cause
}

func SimulateLayeredCheckout(sku string, stock int) error {
	if sku == "MISSING" {
		repoErr := fmt.Errorf("repo.FindSKU(%q): %w", sku, ErrNotFound)
		return fmt.Errorf("service.Checkout: %w", &AppError{
			Code:       "SKU_NOT_FOUND",
			HTTPStatus: http.StatusNotFound,
			Message:    "商品不存在",
			Cause:      repoErr,
		})
	}
	if stock <= 0 {
		return fmt.Errorf("service.Checkout(sku=%s): %w", sku, &AppError{
			Code:       "OUT_OF_STOCK",
			HTTPStatus: http.StatusConflict,
			Message:    "商品已售罄",
			Cause:      ErrOutOfStock,
		})
	}
	return nil
}

// ValidateSignup 使用 Go 1.20+ errors.Join 一次性收集多个字段校验错误
func ValidateSignup(name, email string) error {
	var errs []error
	if len([]rune(name)) < 2 {
		errs = append(errs, ErrShortName)
	}
	hasAt := false
	for _, r := range email {
		if r == '@' {
			hasAt = true
			break
		}
	}
	if !hasAt {
		errs = append(errs, ErrInvalidEmail)
	}
	return errors.Join(errs...)
}

// SafeExecute 演示在顶层边界通过 defer + recover 拦截意外 panic，转化为普通 error 返回
func SafeExecute(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic recovered: %v", r)
		}
	}()
	fn()
	return nil
}
