package db

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/lab02-pg-lock-and-sqlc/internal/db/sqlc"
)

// DefaultDatabaseURL 指向 infra/docker-compose.yml 启动的本地 PostgreSQL 16 默认库（postgres）。
// 这样不会污染预留给项目二（flashflow）与项目三（aethergate）的独立业务数据库。
const DefaultDatabaseURL = "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"

// ResolveDatabaseURL 优先读取环境变量 DATABASE_URL，未设置时回落到本机 Docker 默认连接串。
func ResolveDatabaseURL() string {
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn
	}
	return DefaultDatabaseURL
}

// PoolConfig 封装生产级 pgxpool 核心调优参数。
type PoolConfig struct {
	DatabaseURL       string
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
	ConnectTimeout    time.Duration
}

// DefaultPoolConfig 返回面向单机多核 + 本地 PostgreSQL（max_connections=200）的保守稳健默认值。
func DefaultPoolConfig(databaseURL string) PoolConfig {
	return PoolConfig{
		DatabaseURL:       databaseURL,
		MaxConns:          25,
		MinConns:          5,
		MaxConnLifetime:   30 * time.Minute,
		MaxConnIdleTime:   5 * time.Minute,
		HealthCheckPeriod: 1 * time.Minute,
		ConnectTimeout:    5 * time.Second,
	}
}

// NewPool 创建、配置并验证（Ping）PostgreSQL 连接池。
// 注意：pgxpool.New 本身只是懒创建连接池，必须显式调用 Ping 实现“启动期 Fail-Fast”！
func NewPool(ctx context.Context, cfg PoolConfig) (*pgxpool.Pool, error) {
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = ResolveDatabaseURL()
	}

	pgCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}

	if cfg.MaxConns > 0 {
		pgCfg.MaxConns = cfg.MaxConns
	}
	if cfg.MinConns > 0 {
		pgCfg.MinConns = cfg.MinConns
	}
	if cfg.MaxConnLifetime > 0 {
		pgCfg.MaxConnLifetime = cfg.MaxConnLifetime
	}
	if cfg.MaxConnIdleTime > 0 {
		pgCfg.MaxConnIdleTime = cfg.MaxConnIdleTime
	}
	if cfg.HealthCheckPeriod > 0 {
		pgCfg.HealthCheckPeriod = cfg.HealthCheckPeriod
	}
	if cfg.ConnectTimeout > 0 {
		pgCfg.ConnConfig.ConnectTimeout = cfg.ConnectTimeout
	}

	// 生产防护：为每个新建立的底层会话设置防长事务锁死超时（不干扰正常业务，但兜底死锁与僵尸连接）
	pgCfg.ConnConfig.RuntimeParams["lock_timeout"] = "5000"                        // 等锁超过 5 秒主动报错放弃
	pgCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "15000" // 开启事务后闲置 15 秒自动踢掉

	pool, err := pgxpool.NewWithConfig(ctx, pgCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgxpool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres failed (is Docker core profile running?): %w", err)
	}

	return pool, nil
}

// TxRunner 抽象“在数据库事务中执行一组 sqlc.Querier 操作”的能力。
// 这是 Clean Architecture 中解耦 Service 层与底层 *pgxpool.Pool 的关键小接口：
// 生产环境传入 *PGStore，单元测试可以轻松传入纯内存 FakeTxRunner 实现零 DB 单测！
type TxRunner interface {
	Queries() sqlc.Querier
	WithTx(ctx context.Context, fn func(q sqlc.Querier) error) error
	WithTxOptions(ctx context.Context, opts pgx.TxOptions, fn func(q sqlc.Querier) error) error
}

// PGStore 包装 *pgxpool.Pool 与 sqlc.Queries，实现 TxRunner 接口。
type PGStore struct {
	pool    *pgxpool.Pool
	queries *sqlc.Queries
}

var _ TxRunner = (*PGStore)(nil)

// NewPGStore 构造基于 pgxpool 的仓储与事务执行器。
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{
		pool:    pool,
		queries: sqlc.New(pool),
	}
}

// Pool 暴露底层连接池供专项实验（如 MVCC 物理列 xmin/ctid 探测）使用。
func (s *PGStore) Pool() *pgxpool.Pool {
	return s.pool
}

// Queries 返回非事务态的默认 sqlc.Querier。
func (s *PGStore) Queries() sqlc.Querier {
	return s.queries
}

// WithTx 以默认隔离级别（PostgreSQL 默认为 READ COMMITTED）开启事务并自动 Commit / Rollback。
func (s *PGStore) WithTx(ctx context.Context, fn func(q sqlc.Querier) error) error {
	return s.WithTxOptions(ctx, pgx.TxOptions{}, fn)
}

// WithTxOptions 允许按业务需要显式指定隔离级别（如 pgx.RepeatableRead）与只读标志。
// 遵循“黄金事务安全模板”：
// 1. 立即 defer tx.Rollback(ctx)（一旦已 Commit，Rollback 返回 pgx.ErrTxClosed 可安全忽略）
// 2. 捕获业务错误与 panic，绝不让未提交事务泄漏连接回连接池！
func (s *PGStore) WithTxOptions(ctx context.Context, opts pgx.TxOptions, fn func(q sqlc.Querier) error) error {
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		// 使用 context.WithoutCancel 防止上层 ctx 已取消时 Rollback 发不出去导致连接残留事务态
		_ = tx.Rollback(context.WithoutCancel(ctx))
	}()

	qtx := s.queries.WithTx(tx)
	if err := fn(qtx); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
