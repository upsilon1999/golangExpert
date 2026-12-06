package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
)

// Store 封装 pgxpool.Pool 与 sqlc.Queries，提供统一的事务边界执行器（InTx）。
// Service 层不直接操作 pgx.Tx 生命周期，避免遗漏 defer tx.Rollback 导致数据库连接永久泄漏！
type Store struct {
	pool    *pgxpool.Pool
	queries *sqlc.Queries
}

// NewStore 构造 PostgreSQL 仓储门面。
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:    pool,
		queries: sqlc.New(pool),
	}
}

// Queries 返回非事务查询器。
func (s *Store) Queries() sqlc.Querier {
	return s.queries
}

// Pool 返回底层连接池（仅供健康检查 / 指标采集使用）。
func (s *Store) Pool() *pgxpool.Pool {
	return s.pool
}

// InTx 开启 PostgreSQL 事务并执行 fn：
// - 发生任何 error 或 panic 时自动安全 Rollback，绝不泄漏连接；
// - 若因连接池打满或行锁等待超时触发 context.DeadlineExceeded，映射为明确的领域错误。
func (s *Store) InTx(ctx context.Context, fn func(q sqlc.Querier) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return TranslateError(fmt.Errorf("begin tx: %w", err))
	}
	defer func() {
		// Commit 成功后再次调用 Rollback 会返回 pgx.ErrTxClosed，属于预期安全空操作
		_ = tx.Rollback(context.Background())
	}()

	if err := fn(s.queries.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return TranslateError(fmt.Errorf("commit tx: %w", err))
	}
	return nil
}

// IsUniqueViolation 判断错误是否为 PostgreSQL 唯一约束冲突（SQLSTATE 23505）。
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// TranslateError 将常见底层数据库超时/连接池耗尽错误映射为可读领域错误。
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", domain.ErrDBTimeoutOrPoolFull, err)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "57014", "55P03": // query_canceled / lock_not_available
			return fmt.Errorf("%w: pg code=%s %s", domain.ErrDBTimeoutOrPoolFull, pgErr.Code, pgErr.Message)
		}
	}
	return err
}
