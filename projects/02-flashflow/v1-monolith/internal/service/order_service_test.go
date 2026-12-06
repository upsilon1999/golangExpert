package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
)

// fakeStore 纯内存模拟 TxRunner + sqlc.Querier，支持零 DB 毫秒级单元测试核心订单逻辑。
type fakeStore struct {
	mu               sync.Mutex
	products         map[int64]sqlc.GetProductWithInventoryRow
	inventories      map[int64]sqlc.Inventory
	ordersByID       map[int64]sqlc.Order
	ordersByIdemKey  map[string]sqlc.Order
	nextOrderID      int64
	forceOptConflict bool
}

func newFakeStore() *fakeStore {
	now := time.Now()
	return &fakeStore{
		products: map[int64]sqlc.GetProductWithInventoryRow{
			1: {
				ID:             1,
				Sku:            "FLASH-PHONE-001",
				Name:           "AetherPhone",
				PriceCents:     499900,
				IsFlashSale:    true,
				Status:         "active",
				TotalStock:     5,
				AvailableStock: 5,
				Version:        1,
				CreatedAt:      now,
				UpdatedAt:      now,
			},
		},
		inventories: map[int64]sqlc.Inventory{
			1: {ProductID: 1, TotalStock: 5, AvailableStock: 5, Version: 1, UpdatedAt: now},
		},
		ordersByID:      make(map[int64]sqlc.Order),
		ordersByIdemKey: make(map[string]sqlc.Order),
		nextOrderID:     1,
	}
}

func (f *fakeStore) Queries() sqlc.Querier { return f }

func (f *fakeStore) InTx(_ context.Context, fn func(q sqlc.Querier) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fn(f)
}

func (f *fakeStore) GetProductWithInventory(_ context.Context, id int64) (sqlc.GetProductWithInventoryRow, error) {
	p, ok := f.products[id]
	if !ok {
		return sqlc.GetProductWithInventoryRow{}, pgx.ErrNoRows
	}
	inv := f.inventories[id]
	p.AvailableStock = inv.AvailableStock
	p.Version = inv.Version
	return p, nil
}

func (f *fakeStore) GetInventoryForUpdate(_ context.Context, productID int64) (sqlc.Inventory, error) {
	inv, ok := f.inventories[productID]
	if !ok {
		return sqlc.Inventory{}, pgx.ErrNoRows
	}
	return inv, nil
}

func (f *fakeStore) GetInventorySnapshot(ctx context.Context, productID int64) (sqlc.Inventory, error) {
	return f.GetInventoryForUpdate(ctx, productID)
}

func (f *fakeStore) DeductInventoryPessimistic(_ context.Context, arg sqlc.DeductInventoryPessimisticParams) (sqlc.Inventory, error) {
	inv, ok := f.inventories[arg.ProductID]
	if !ok || inv.AvailableStock < arg.Quantity {
		return sqlc.Inventory{}, pgx.ErrNoRows
	}
	inv.AvailableStock -= arg.Quantity
	inv.Version++
	f.inventories[arg.ProductID] = inv
	return inv, nil
}

func (f *fakeStore) DeductInventoryOptimistic(_ context.Context, arg sqlc.DeductInventoryOptimisticParams) (int64, error) {
	if f.forceOptConflict {
		return 0, nil
	}
	inv, ok := f.inventories[arg.ProductID]
	if !ok || inv.Version != arg.Version || inv.AvailableStock < arg.Quantity {
		return 0, nil
	}
	inv.AvailableStock -= arg.Quantity
	inv.Version++
	f.inventories[arg.ProductID] = inv
	return 1, nil
}

func (f *fakeStore) SetInventoryStockUnsafe(_ context.Context, arg sqlc.SetInventoryStockUnsafeParams) (sqlc.Inventory, error) {
	inv := f.inventories[arg.ProductID]
	inv.AvailableStock = arg.AvailableStock
	inv.Version++
	f.inventories[arg.ProductID] = inv
	return inv, nil
}

func (f *fakeStore) CreateOrder(_ context.Context, arg sqlc.CreateOrderParams) (sqlc.Order, error) {
	o := sqlc.Order{
		ID:             f.nextOrderID,
		OrderNo:        arg.OrderNo,
		UserID:         arg.UserID,
		ProductID:      arg.ProductID,
		Quantity:       arg.Quantity,
		UnitPriceCents: arg.UnitPriceCents,
		TotalCents:     arg.TotalCents,
		Status:         arg.Status,
		IdempotencyKey: arg.IdempotencyKey,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	f.nextOrderID++
	f.ordersByID[o.ID] = o
	f.ordersByIdemKey[o.IdempotencyKey] = o
	return o, nil
}

func (f *fakeStore) GetOrderByIdempotencyKey(_ context.Context, key string) (sqlc.Order, error) {
	o, ok := f.ordersByIdemKey[key]
	if !ok {
		return sqlc.Order{}, pgx.ErrNoRows
	}
	return o, nil
}

func (f *fakeStore) GetOrderByID(_ context.Context, id int64) (sqlc.Order, error) {
	o, ok := f.ordersByID[id]
	if !ok {
		return sqlc.Order{}, pgx.ErrNoRows
	}
	return o, nil
}

func (f *fakeStore) ListUserOrdersCursor(_ context.Context, _ sqlc.ListUserOrdersCursorParams) ([]sqlc.Order, error) {
	return []sqlc.Order{}, nil
}

// Unused Querier methods for this unit test stub:
func (f *fakeStore) CreateInventory(context.Context, sqlc.CreateInventoryParams) (sqlc.Inventory, error) {
	return sqlc.Inventory{}, nil
}
func (f *fakeStore) CreateProduct(context.Context, sqlc.CreateProductParams) (sqlc.Product, error) {
	return sqlc.Product{}, nil
}
func (f *fakeStore) CreateUser(context.Context, sqlc.CreateUserParams) (sqlc.User, error) {
	return sqlc.User{}, nil
}
func (f *fakeStore) DeleteOrdersByProduct(context.Context, int64) error { return nil }
func (f *fakeStore) GetProductBySKU(context.Context, string) (sqlc.Product, error) {
	return sqlc.Product{}, pgx.ErrNoRows
}
func (f *fakeStore) GetProductOrderStats(context.Context, int64) (sqlc.GetProductOrderStatsRow, error) {
	return sqlc.GetProductOrderStatsRow{}, nil
}
func (f *fakeStore) GetUserByEmail(context.Context, string) (sqlc.User, error) {
	return sqlc.User{}, pgx.ErrNoRows
}
func (f *fakeStore) GetUserByID(context.Context, int64) (sqlc.User, error) {
	return sqlc.User{}, pgx.ErrNoRows
}
func (f *fakeStore) ListActiveProductsCursor(context.Context, sqlc.ListActiveProductsCursorParams) ([]sqlc.ListActiveProductsCursorRow, error) {
	return nil, nil
}
func (f *fakeStore) ResetProductStock(context.Context, sqlc.ResetProductStockParams) (sqlc.Inventory, error) {
	return sqlc.Inventory{}, nil
}

func TestOrderServiceSeckillIdempotencyAndIDOR(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	m := metrics.New(nil)
	svc := NewOrderService(st, nil, m, nil, OrderServiceOptions{
		AllowLabModes: true,
		QueryTimeout:  2 * time.Second,
	})

	// 1. 首次携带幂等键下单成功（库存 5 -> 3）
	res1, err := svc.PlaceSeckillOrder(ctx, PlaceSeckillInput{
		UserID:         100,
		ProductID:      1,
		Quantity:       2,
		IdempotencyKey: "req-idem-001",
		Mode:           domain.SeckillModePessimistic,
	})
	if err != nil {
		t.Fatalf("first seckill failed: %v", err)
	}
	if res1.IdempotentHit || res1.Order.TotalCents != 999800 {
		t.Fatalf("unexpected first result: %+v", res1)
	}
	if st.inventories[1].AvailableStock != 3 {
		t.Fatalf("expected stock 3, got %d", st.inventories[1].AvailableStock)
	}

	// 2. 相同幂等键重试 -> 返回同一订单，绝不重复扣库存！
	res2, err := svc.PlaceSeckillOrder(ctx, PlaceSeckillInput{
		UserID:         100,
		ProductID:      1,
		Quantity:       2,
		IdempotencyKey: "req-idem-001",
		Mode:           domain.SeckillModePessimistic,
	})
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if !res2.IdempotentHit || res2.Order.ID != res1.Order.ID {
		t.Fatalf("expected idempotent hit returning same order, got %+v", res2)
	}
	if st.inventories[1].AvailableStock != 3 {
		t.Fatalf("idempotent retry must not deduct stock again, got %d", st.inventories[1].AvailableStock)
	}

	// 3. 防水平越权（IDOR）：用户 200 企图查询用户 100 的订单必须返回 403 Forbidden
	if _, err := svc.GetOrderByID(ctx, 200, domain.RoleUser, res1.Order.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for IDOR access, got %v", err)
	}
	// 本人与 Admin 可正常查看
	if _, err := svc.GetOrderByID(ctx, 100, domain.RoleUser, res1.Order.ID); err != nil {
		t.Fatalf("owner should read own order, got %v", err)
	}
	if _, err := svc.GetOrderByID(ctx, 999, domain.RoleAdmin, res1.Order.ID); err != nil {
		t.Fatalf("admin should read any order, got %v", err)
	}

	// 4. 库存不足（剩余 3，买 4 件）返回 ErrInsufficientStock
	if _, err := svc.PlaceSeckillOrder(ctx, PlaceSeckillInput{
		UserID:    100,
		ProductID: 1,
		Quantity:  4,
		Mode:      domain.SeckillModePessimistic,
	}); !errors.Is(err, domain.ErrInsufficientStock) {
		t.Fatalf("expected ErrInsufficientStock, got %v", err)
	}

	// 5. 乐观锁冲突返回 ErrConcurrencyConflict
	st.forceOptConflict = true
	if _, err := svc.PlaceSeckillOrder(ctx, PlaceSeckillInput{
		UserID:    100,
		ProductID: 1,
		Quantity:  1,
		Mode:      domain.SeckillModeOptimistic,
	}); !errors.Is(err, domain.ErrConcurrencyConflict) {
		t.Fatalf("expected ErrConcurrencyConflict, got %v", err)
	}
}

func TestOrderServiceRejectsLabModesWhenDisabled(t *testing.T) {
	st := newFakeStore()
	svc := NewOrderService(st, nil, nil, nil, OrderServiceOptions{
		AllowLabModes: false,
	})
	if _, err := svc.PlaceSeckillOrder(context.Background(), PlaceSeckillInput{
		UserID:    100,
		ProductID: 1,
		Quantity:  1,
		Mode:      domain.SeckillModeUnsafe,
	}); !errors.Is(err, domain.ErrLabModeDisabled) {
		t.Fatalf("expected ErrLabModeDisabled when AllowLabModes=false, got %v", err)
	}
}
