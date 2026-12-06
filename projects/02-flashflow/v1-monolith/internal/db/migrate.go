package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/migrations"
)

// ApplyEmbeddedMigrations 执行嵌入的建表迁移脚本（幂等 IF NOT EXISTS）。
// 说明：生产 CI/CD 通常使用 golang-migrate CLI 管理版本表；
// 在本地教学单体中内嵌自动迁移，保证学员启动 Docker 后一行 `go run ./cmd/server` 即可开箱运行。
func ApplyEmbeddedMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	rawSQL, err := migrations.FS.ReadFile("000001_init_schema.up.sql")
	if err != nil {
		return fmt.Errorf("read embedded up migration: %w", err)
	}
	if _, err := pool.Exec(ctx, string(rawSQL)); err != nil {
		return fmt.Errorf("apply up migration: %w", err)
	}
	return nil
}

// SeedDemoData 幂等写入教学与压测用初始账号及秒杀商品。
// 通过注入 hashPassword 函数避免 db 包反向依赖 auth 包，保持单向清晰依赖。
func SeedDemoData(ctx context.Context, pool *pgxpool.Pool, hashPassword func(string) (string, error)) error {
	q := sqlc.New(pool)

	seedUsers := []struct {
		email    string
		username string
		password string
		role     string
	}{
		{email: "admin@flashflow.dev", username: "FlashAdmin", password: "Admin#2026", role: "admin"},
		{email: "demo@flashflow.dev", username: "FlashBuyer", password: "User#2026", role: "user"},
	}

	for _, u := range seedUsers {
		_, err := q.GetUserByEmail(ctx, u.email)
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check seed user %s: %w", u.email, err)
		}
		hashed, err := hashPassword(u.password)
		if err != nil {
			return fmt.Errorf("hash seed user %s password: %w", u.email, err)
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{
			Email:        u.email,
			Username:     u.username,
			PasswordHash: hashed,
			Role:         u.role,
		}); err != nil {
			return fmt.Errorf("insert seed user %s: %w", u.email, err)
		}
	}

	seedProducts := []struct {
		sku         string
		name        string
		description string
		priceCents  int64
		stock       int32
	}{
		{
			sku:         "FLASH-PHONE-001",
			name:        "AetherPhone 16 Pro 限量秒杀版",
			description: "FlashFlow V1/V2 压测主力热点 SKU：初始 50 件，高并发下将集中冲击同一行 PostgreSQL 库存锁。",
			priceCents:  499900,
			stock:       50,
		},
		{
			sku:         "FLASH-GPU-002",
			name:        "RTX 5090 开发者算力卡",
			description: "超低库存高价值秒杀商品，适合验证 0 超卖与乐观锁高冲突表现。",
			priceCents:  1299900,
			stock:       20,
		},
		{
			sku:         "FLASH-KEYB-003",
			name:        "Gopher 定制机械键盘（静音红轴）",
			description: "常规限量活动商品，用于演示商品列表游标分页与 Redis Cache-Aside 缓存命中。",
			priceCents:  59900,
			stock:       100,
		},
	}

	for _, p := range seedProducts {
		_, err := q.GetProductBySKU(ctx, p.sku)
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check seed product %s: %w", p.sku, err)
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin seed product tx: %w", err)
		}
		qtx := q.WithTx(tx)
		prod, err := qtx.CreateProduct(ctx, sqlc.CreateProductParams{
			Sku:         p.sku,
			Name:        p.name,
			Description: p.description,
			PriceCents:  p.priceCents,
			IsFlashSale: true,
			Status:      "active",
		})
		if err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("insert seed product %s: %w", p.sku, err)
		}
		if _, err := qtx.CreateInventory(ctx, sqlc.CreateInventoryParams{
			ProductID:      prod.ID,
			TotalStock:     p.stock,
			AvailableStock: p.stock,
		}); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("insert seed inventory %s: %w", p.sku, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit seed product %s: %w", p.sku, err)
		}
	}

	return nil
}
