package service_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/cache"
	"example.com/flashflow-v1/internal/db"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
	"example.com/flashflow-v1/internal/repository/pg"
	"example.com/flashflow-v1/internal/service"
)

// TestIntegration_SeckillConcurrencyModes 连接本机 Docker PostgreSQL 16 + Redis 7 执行真实并发压测验证：
// 运行方式（Windows PowerShell）：
//
//	$env:FLASHFLOW_INTEGRATION="1"
//	go test -v -race -run TestIntegration ./internal/service
//
// 验证目标：
//  1. pessimistic（SELECT ... FOR UPDATE）：60 并发抢 20 库存 -> 严格 20 单成功、0 超卖、库存归 0；
//  2. unsafe（无锁先读后写）：60 并发抢 20 库存 -> 复现丢失更新超卖（total_sold > 20）；
//  3. 并发幂等键去重：20 并发携带同一 idempotency_key -> 仅扣 1 次库存、生成 1 笔订单。
func TestIntegration_SeckillConcurrencyModes(t *testing.T) {
	if os.Getenv("FLASHFLOW_INTEGRATION") != "1" {
		t.Skip("set FLASHFLOW_INTEGRATION=1 with Docker core profile running to execute integration tests")
	}

	ctx := context.Background()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/flashflow?sslmode=disable"
	}
	redisAddr := os.Getenv("REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "localhost:6379"
	}

	pool, err := db.NewPool(ctx, db.PoolConfig{
		DSN:            dsn,
		MaxConns:       20,
		MinConns:       2,
		ConnectTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(ctx, pool); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if err := db.SeedDemoData(ctx, pool, auth.HashPassword); err != nil {
		t.Fatalf("seed demo data: %v", err)
	}

	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	defer func() { _ = rdb.Close() }()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping redis: %v", err)
	}

	store := pg.NewStore(pool)
	prodCache := cache.NewProductCache(rdb, 30*time.Second, 10*time.Second)
	prom := metrics.New(pool)
	prodSvc := service.NewProductService(store, prodCache, prom, nil)
	orderSvc := service.NewOrderService(store, prodCache, prom, nil, service.OrderServiceOptions{
		AllowLabModes: true,
		QueryTimeout:  5 * time.Second,
	})

	demoUser, err := store.Queries().GetUserByEmail(ctx, "demo@flashflow.dev")
	if err != nil {
		t.Fatalf("get demo user: %v", err)
	}
	prodRow, err := store.Queries().GetProductBySKU(ctx, "FLASH-PHONE-001")
	if err != nil {
		t.Fatalf("get seed product: %v", err)
	}

	t.Run("pessimistic_zero_oversell", func(t *testing.T) {
		if _, err := prodSvc.ResetStock(ctx, prodRow.ID, 20, true); err != nil {
			t.Fatalf("reset stock: %v", err)
		}

		const workers = 60
		start := make(chan struct{})
		var wg sync.WaitGroup
		var okCount, oosCount, otherErr atomic.Int64

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := orderSvc.PlaceSeckillOrder(ctx, service.PlaceSeckillInput{
					UserID:    demoUser.ID,
					ProductID: prodRow.ID,
					Quantity:  1,
					Mode:      domain.SeckillModePessimistic,
				})
				switch {
				case err == nil:
					okCount.Add(1)
				case errors.Is(err, domain.ErrInsufficientStock):
					oosCount.Add(1)
				default:
					otherErr.Add(1)
					t.Errorf("unexpected error in pessimistic mode: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()

		stats, err := prodSvc.GetOrderStats(ctx, prodRow.ID)
		if err != nil {
			t.Fatalf("get stats: %v", err)
		}
		t.Logf("[pessimistic] success=%d out_of_stock=%d db_orders=%d available_stock=%d oversold=%d",
			okCount.Load(), oosCount.Load(), stats.OrderCount, stats.AvailableStock, stats.OversoldCount)

		if okCount.Load() != 20 || stats.TotalSold != 20 || stats.AvailableStock != 0 || stats.OversoldCount != 0 {
			t.Fatalf("expected exact 20 sold & 0 oversold, got stats=%+v", stats)
		}
	})

	t.Run("unsafe_reproduces_oversell", func(t *testing.T) {
		if _, err := prodSvc.ResetStock(ctx, prodRow.ID, 20, true); err != nil {
			t.Fatalf("reset stock: %v", err)
		}

		const workers = 60
		start := make(chan struct{})
		var wg sync.WaitGroup
		var okCount atomic.Int64

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := orderSvc.PlaceSeckillOrder(ctx, service.PlaceSeckillInput{
					UserID:          demoUser.ID,
					ProductID:       prodRow.ID,
					Quantity:        1,
					Mode:            domain.SeckillModeUnsafe,
					SimulatedWorkMs: 10,
				}); err == nil {
					okCount.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		stats, err := prodSvc.GetOrderStats(ctx, prodRow.ID)
		if err != nil {
			t.Fatalf("get stats: %v", err)
		}
		t.Logf("[unsafe] success=%d db_orders=%d total_sold=%d available_stock=%d oversold=%d",
			okCount.Load(), stats.OrderCount, stats.TotalSold, stats.AvailableStock, stats.OversoldCount)

		if stats.TotalSold <= 20 || stats.OversoldCount == 0 {
			t.Fatalf("expected unsafe mode to reproduce oversell (>20), got stats=%+v", stats)
		}
	})

	t.Run("concurrent_idempotency_key_dedup", func(t *testing.T) {
		if _, err := prodSvc.ResetStock(ctx, prodRow.ID, 10, true); err != nil {
			t.Fatalf("reset stock: %v", err)
		}

		const workers = 20
		const fixedKey = "idem-concurrent-verify-001"
		start := make(chan struct{})
		var wg sync.WaitGroup
		var firstOrderID atomic.Int64

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := orderSvc.PlaceSeckillOrder(ctx, service.PlaceSeckillInput{
					UserID:         demoUser.ID,
					ProductID:      prodRow.ID,
					Quantity:       1,
					IdempotencyKey: fixedKey,
					Mode:           domain.SeckillModePessimistic,
				})
				if err != nil {
					t.Errorf("concurrent idempotent call failed: %v", err)
					return
				}
				firstOrderID.CompareAndSwap(0, res.Order.ID)
				if res.Order.ID != firstOrderID.Load() {
					t.Errorf("expected same order ID %d, got %d", firstOrderID.Load(), res.Order.ID)
				}
			}()
		}
		close(start)
		wg.Wait()

		stats, err := prodSvc.GetOrderStats(ctx, prodRow.ID)
		if err != nil {
			t.Fatalf("get stats: %v", err)
		}
		if stats.OrderCount != 1 || stats.AvailableStock != 9 {
			t.Fatalf("expected exactly 1 order & 9 remaining stock, got stats=%+v", stats)
		}
	})

	// 恢复默认 50 库存，保持环境整洁
	_, _ = prodSvc.ResetStock(ctx, prodRow.ID, 50, true)
}
