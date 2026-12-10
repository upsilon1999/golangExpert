package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/migrations"
)

// ApplyEmbeddedMigrations 幂等应用 V2 迁移脚本（向下兼容 V1 表结构，新增 Outbox / Consumer / InventoryDeduction 表）。
func ApplyEmbeddedMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	rawSQL, err := migrations.FS.ReadFile("000001_init_v2_schema.up.sql")
	if err != nil {
		return fmt.Errorf("read embedded v2 migration: %w", err)
	}
	if _, err := pool.Exec(ctx, string(rawSQL)); err != nil {
		return fmt.Errorf("apply v2 migration: %w", err)
	}
	return nil
}

// SeedDemoData 幂等写入与 V1 一致的演示账号和热点秒杀商品，支持同机无缝压测对比。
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
			description: "FlashFlow V1/V2 同机对比压测主力热点 SKU：初始 50 件，高并发下直观对比单行锁 vs Redis Lua + Redpanda 削峰。",
			priceCents:  499900,
			stock:       50,
		},
		{
			sku:         "FLASH-GPU-002",
			name:        "RTX 5090 开发者算力卡",
			description: "超低库存高价值秒杀商品，适合验证 Redis Lua 预扣 + gRPC 幂等核销零超卖。",
			priceCents:  1299900,
			stock:       20,
		},
		{
			sku:         "FLASH-KEYB-003",
			name:        "Gopher 定制机械键盘（静音红轴）",
			description: "常规限量活动商品，用于演示游标分页与 Cache-Aside + singleflight 缓存命中。",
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
