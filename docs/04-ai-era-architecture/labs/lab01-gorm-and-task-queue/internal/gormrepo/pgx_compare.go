package gormrepo

import (
	"context"
	"errors"
	"fmt"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGXDirectRepo 使用原生 pgx/v5（等价于 sqlc 生成的零反射强类型代码）查询完全相同的表，
// 专门用于与 GORM 进行同表、同连接池、同查询语句的真实 Benchmark 性能与内存分配对照。
type PGXDirectRepo struct {
	pool *pgxpool.Pool
}

func NewPGXDirectRepo(ctx context.Context, dsn string) (*PGXDirectRepo, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse pgx config: %w", err)
	}
	cfg.MaxConns = 25
	cfg.MinConns = 5
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgxpool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pgxpool: %w", err)
	}
	return &PGXDirectRepo{pool: pool}, nil
}

func (p *PGXDirectRepo) Close() {
	p.pool.Close()
}

// GetTenantByID 对应 sqlc 生成的零反射扫描代码。
func (p *PGXDirectRepo) GetTenantByID(ctx context.Context, id int64) (*domain.Tenant, error) {
	const q = `
		SELECT id, name, email, quota_limit, is_active, created_at, updated_at
		FROM lab_gorm_tenants
		WHERE id = $1 AND deleted_at IS NULL
		LIMIT 1`

	var t domain.Tenant
	err := p.pool.QueryRow(ctx, q, id).Scan(
		&t.ID, &t.Name, &t.Email, &t.QuotaLimit, &t.IsActive, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrTenantNotFound
		}
		return nil, err
	}
	return &t, nil
}
