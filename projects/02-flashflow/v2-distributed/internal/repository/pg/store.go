package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
)

// Store 封装 pgxpool 与 sqlc.Queries，提供统一的 InTx 事务模板。
type Store struct {
	pool    *pgxpool.Pool
	queries *sqlc.Queries
	timeout time.Duration
}

func NewStore(pool *pgxpool.Pool, queryTimeout time.Duration) *Store {
	if queryTimeout <= 0 {
		queryTimeout = 2 * time.Second
	}
	return &Store{
		pool:    pool,
		queries: sqlc.New(pool),
		timeout: queryTimeout,
	}
}

func (s *Store) Queries() sqlc.Querier {
	return s.queries
}

// InTx 在单一数据库事务内执行 fn，确保出现错误或 Panic 时可靠回滚。
func (s *Store) InTx(ctx context.Context, fn func(q sqlc.Querier) error) error {
	txCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		txCtx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	tx, err := s.pool.BeginTx(txCtx, pgx.TxOptions{})
	if err != nil {
		return TranslateError(fmt.Errorf("begin tx: %w", err))
	}

	committed := false
	defer func() {
		if !committed {
			rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer rbCancel()
			_ = tx.Rollback(rbCtx)
		}
	}()

	if err := fn(s.queries.WithTx(tx)); err != nil {
		return err
	}

	if err := tx.Commit(txCtx); err != nil {
		return TranslateError(fmt.Errorf("commit tx: %w", err))
	}
	committed = true
	return nil
}

// IsUniqueViolation 判断错误是否为 PostgreSQL 唯一约束冲突（SQLSTATE 23505）。
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// TranslateError 将底层数据库超时/连接池耗尽错误转换为语义清晰的领域错误。
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %v", domain.ErrServiceOverloaded, err)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "57014", "53300", "55P03":
			return fmt.Errorf("%w: pg code %s: %s", domain.ErrServiceOverloaded, pgErr.Code, pgErr.Message)
		}
	}
	return err
}
