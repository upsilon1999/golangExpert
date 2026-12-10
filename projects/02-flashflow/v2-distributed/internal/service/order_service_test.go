package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/metrics"
)

// fakeSeckillStock 用互斥锁精确模拟单线程 Redis Lua 原子脚本语义。
type fakeSeckillStock struct {
	mu       sync.Mutex
	stock    map[int64]int64
	deducted map[string]int32
}

func newFakeSeckillStock(productID int64, initStock int64) *fakeSeckillStock {
	return &fakeSeckillStock{
		stock:    map[int64]int64{productID: initStock},
		deducted: make(map[string]int32),
	}
}

func (f *fakeSeckillStock) PreDeduct(_ context.Context, productID int64, qty int32, idempKey string) (cache.PreDeductResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.deducted[idempKey]; ok {
		return cache.PreDeductResult{Code: cache.LuaCodeDuplicate, RemainingStock: f.stock[productID]}, nil
	}
	cur, ok := f.stock[productID]
	if !ok {
		return cache.PreDeductResult{Code: cache.LuaCodeNotInitialized}, nil
	}
	if cur < int64(qty) {
		return cache.PreDeductResult{Code: cache.LuaCodeInsufficientStock, RemainingStock: cur}, nil
	}
	f.stock[productID] = cur - int64(qty)
	f.deducted[idempKey] = qty
	return cache.PreDeductResult{Code: cache.LuaCodeSucceeded, RemainingStock: f.stock[productID]}, nil
}

func (f *fakeSeckillStock) Rollback(_ context.Context, productID int64, idempKey string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	qty, ok := f.deducted[idempKey]
	if !ok {
		return false, nil
	}
	delete(f.deducted, idempKey)
	f.stock[productID] += int64(qty)
	return true, nil
}

func (f *fakeSeckillStock) InitStockIfAbsent(_ context.Context, productID int64, stock int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.stock[productID]; !exists {
		f.stock[productID] = int64(stock)
	}
	return nil
}

func (f *fakeSeckillStock) ResetStock(_ context.Context, productID int64, stock int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stock[productID] = int64(stock)
	f.deducted = make(map[string]int32)
	return nil
}

func (f *fakeSeckillStock) GetStock(_ context.Context, productID int64) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.stock[productID]
	return v, ok, nil
}

type fakeOrderQuerier struct {
	sqlc.Querier
	mu          sync.Mutex
	failTx      bool
	dbReadCount atomic.Int64
	orders      []sqlc.Order
	outboxes    []sqlc.OutboxEvent
}

type fakeOrderStore struct {
	q *fakeOrderQuerier
}

func newFakeOrderStore() *fakeOrderStore {
	return &fakeOrderStore{q: &fakeOrderQuerier{}}
}

func (s *fakeOrderStore) Queries() sqlc.Querier { return s.q }
func (s *fakeOrderStore) InTx(_ context.Context, fn func(q sqlc.Querier) error) error {
	if s.q.failTx {
		return errors.New("simulated pg tx failure")
	}
	return fn(s.q)
}

func (q *fakeOrderQuerier) GetProductWithInventory(_ context.Context, id int64) (sqlc.GetProductWithInventoryRow, error) {
	q.dbReadCount.Add(1)
	time.Sleep(15 * time.Millisecond)
	return sqlc.GetProductWithInventoryRow{
		ID: id, Sku: "FLASH-PHONE-001", Name: "Test Phone", PriceCents: 499900,
		TotalStock: 10, AvailableStock: 10, Status: "active",
	}, nil
}

func (q *fakeOrderQuerier) GetOrderByIdempotencyKey(_ context.Context, key string) (sqlc.Order, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, o := range q.orders {
		if o.IdempotencyKey == key {
			return o, nil
		}
	}
	return sqlc.Order{}, pgx.ErrNoRows
}

func (q *fakeOrderQuerier) CreateOrder(_ context.Context, arg sqlc.CreateOrderParams) (sqlc.Order, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ord := sqlc.Order{
		ID: int64(len(q.orders) + 1), OrderNo: arg.OrderNo, UserID: arg.UserID,
		ProductID: arg.ProductID, Quantity: arg.Quantity, UnitPriceCents: arg.UnitPriceCents,
		TotalCents: arg.TotalCents, Status: arg.Status, IdempotencyKey: arg.IdempotencyKey,
	}
	q.orders = append(q.orders, ord)
	return ord, nil
}

func (q *fakeOrderQuerier) InsertOutboxEvent(_ context.Context, arg sqlc.InsertOutboxEventParams) (sqlc.OutboxEvent, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ev := sqlc.OutboxEvent{ID: int64(len(q.outboxes) + 1), EventID: arg.EventID, AggregateID: arg.AggregateID, Topic: arg.Topic}
	q.outboxes = append(q.outboxes, ev)
	return ev, nil
}

func TestProductService_SingleflightCoalescesConcurrentMisses(t *testing.T) {
	store := newFakeOrderStore()
	m := metrics.New(nil)
	prodSvc := NewProductService(store, nil, nil, m, nil)

	const concurrency = 40
	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			item, err := prodSvc.GetByID(context.Background(), 1)
			if err != nil || item.ID != 1 {
				t.Errorf("GetByID failed: %v", err)
			}
		}()
	}
	wg.Wait()

	// 40 个同毫秒并发读缓存未命中，singleflight 必须合并为极少数（通常仅 1 次）DB 查询！
	if reads := store.q.dbReadCount.Load(); reads > 2 {
		t.Fatalf("expected singleflight to coalesce 40 concurrent reads into ~1 DB call, got %d", reads)
	}
}

func TestOrderService_ConcurrentZeroOversellAndRollbackOnPGFailure(t *testing.T) {
	store := newFakeOrderStore()
	stock := newFakeSeckillStock(1, 10)
	prodSvc := NewProductService(store, nil, stock, metrics.New(nil), nil)
	orderSvc := NewOrderService(store, prodSvc, stock, "flashflow.order.created", metrics.New(nil), nil)

	// 1. 50 并发抢 10 件库存 -> 必须精确成交 10 笔，写入 10 条 Outbox，0 超卖！
	const workers = 50
	var successCount atomic.Int64
	var outOfStockCount atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			_, err := orderSvc.PlaceSeckill(context.Background(), PlaceSeckillInput{
				UserID: 2, ProductID: 1, Quantity: 1, IdempotencyKey: fmt.Sprintf("k-%d", i),
			})
			if err == nil {
				successCount.Add(1)
			} else if errors.Is(err, domain.ErrInsufficientStock) {
				outOfStockCount.Add(1)
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()

	if successCount.Load() != 10 || outOfStockCount.Load() != 40 {
		t.Fatalf("expected 10 success / 40 out_of_stock, got %d / %d", successCount.Load(), outOfStockCount.Load())
	}
	if len(store.q.orders) != 10 || len(store.q.outboxes) != 10 {
		t.Fatalf("expected 10 orders and 10 outbox events, got %d / %d", len(store.q.orders), len(store.q.outboxes))
	}

	// 2. 模拟 PG 写事务失败 -> 必须自动补偿回滚 Redis 预扣库存，严防库存泄漏！
	_ = stock.ResetStock(context.Background(), 1, 5)
	store.q.failTx = true
	_, err := orderSvc.PlaceSeckill(context.Background(), PlaceSeckillInput{
		UserID: 2, ProductID: 1, Quantity: 2, IdempotencyKey: "rollback-case",
	})
	if err == nil {
		t.Fatal("expected error when pg tx fails")
	}
	rem, _, _ := stock.GetStock(context.Background(), 1)
	if rem != 5 {
		t.Fatalf("expected redis stock rolled back to 5 after pg failure, got %d", rem)
	}
}
