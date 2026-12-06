package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/lab02-pg-lock-and-sqlc/migrations"
)

// ApplyEmbeddedMigration 读取嵌入的 000001_init_accounts.up.sql 并执行建表。
// 说明：生产项目通常由 CI/CD 调用 golang-migrate CLI 执行迁移；
// 在本教学 Mini-Lab 中提供此辅助函数，让学员无需先折腾 CLI 安装即可一键跑通实验。
func ApplyEmbeddedMigration(ctx context.Context, pool *pgxpool.Pool) error {
	rawSQL, err := migrations.FS.ReadFile("000001_init_accounts.up.sql")
	if err != nil {
		return fmt.Errorf("read embedded up migration: %w", err)
	}
	if _, err := pool.Exec(ctx, string(rawSQL)); err != nil {
		return fmt.Errorf("apply up migration: %w", err)
	}
	return nil
}

// RollbackEmbeddedMigration 执行 000001_init_accounts.down.sql 清理实验表。
func RollbackEmbeddedMigration(ctx context.Context, pool *pgxpool.Pool) error {
	rawSQL, err := migrations.FS.ReadFile("000001_init_accounts.down.sql")
	if err != nil {
		return fmt.Errorf("read embedded down migration: %w", err)
	}
	if _, err := pool.Exec(ctx, string(rawSQL)); err != nil {
		return fmt.Errorf("apply down migration: %w", err)
	}
	return nil
}
