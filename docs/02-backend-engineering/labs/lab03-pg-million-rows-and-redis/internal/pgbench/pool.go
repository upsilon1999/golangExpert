package pgbench

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultDSN 与 infra/docker-compose.yml 及 infra/.env.example 保持 100% 一致。
const DefaultDSN = "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"

// ResolveDSN 优先读取显式入参，其次读取环境变量 LAB03_PG_DSN，最后回退本地默认值。
func ResolveDSN(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("LAB03_PG_DSN"); v != "" {
		return v
	}
	return DefaultDSN
}

// NewPool 创建带生产安全护栏的 pgxpool 连接池。
// 为什么显式设置超时参数？防止实验或线上出现一条失控慢 SQL 永久占满连接池。
func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}

	cfg.MaxConns = 20
	cfg.MinConns = 2
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second

	// 百万级灌库可能耗时数秒，因此把会话级 statement_timeout 设为 60 秒；
	// 线上 OLTP 业务通常收紧到 3000ms ~ 5000ms。
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "60000"
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "15000"
	cfg.ConnConfig.RuntimeParams["application_name"] = "golangExpert-lab03"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgxpool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres (%s): %w", dsn, err)
	}

	return pool, nil
}
