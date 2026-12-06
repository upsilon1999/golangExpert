package wallet

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// 领域哨兵错误（与数据库实现完全解耦，上层 HTTP/Gin 只需按这些错误映射状态码）
var (
	ErrInvalidAmount       = errors.New("amount must be greater than zero")
	ErrSameAccountTransfer = errors.New("cannot transfer to the same account")
	ErrAccountNotFound     = errors.New("account not found")
	ErrInsufficientBalance = errors.New("insufficient balance")
	ErrDuplicateOwner      = errors.New("account owner already exists")
	ErrOptimisticConflict  = errors.New("optimistic lock conflict after max retries")
	ErrDeadlockDetected    = errors.New("database deadlock detected (SQLSTATE 40P01)")
	ErrSerializationFail   = errors.New("serialization failure (SQLSTATE 40001)")
	ErrLockTimeout         = errors.New("database lock timeout (SQLSTATE 55P03)")
)

// PostgreSQL 标准 SQLSTATE 错误码常量（官方文档 Appendix A）
const (
	pgCodeUniqueViolation      = "23505"
	pgCodeCheckViolation       = "23514"
	pgCodeSerializationFailure = "40001"
	pgCodeDeadlockDetected     = "40P01"
	pgCodeLockNotAvailable     = "55P03"
)

// TranslatePGError 将 pgx / PostgreSQL 底层错误翻译为语义清晰的领域错误，
// 同时使用 %w 保留原始根因以便日志排障。
func TranslatePGError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case pgCodeUniqueViolation:
			return fmt.Errorf("%w (constraint=%s): %w", ErrDuplicateOwner, pgErr.ConstraintName, err)
		case pgCodeCheckViolation:
			return fmt.Errorf("%w (constraint=%s): %w", ErrInsufficientBalance, pgErr.ConstraintName, err)
		case pgCodeDeadlockDetected:
			return fmt.Errorf("%w (detail=%s): %w", ErrDeadlockDetected, pgErr.Detail, err)
		case pgCodeSerializationFailure:
			return fmt.Errorf("%w: %w", ErrSerializationFail, err)
		case pgCodeLockNotAvailable:
			return fmt.Errorf("%w: %w", ErrLockTimeout, err)
		}
	}

	return err
}
