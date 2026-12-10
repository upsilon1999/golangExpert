package cache

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v2/internal/domain"
)

type fakeKV struct {
	mu   sync.Mutex
	data map[string]string
}

func newFakeKV() *fakeKV { return &fakeKV{data: make(map[string]string)} }

func (f *fakeKV) Get(_ context.Context, key string) *redis.StringCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.data[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(v, nil)
}

func (f *fakeKV) Set(_ context.Context, key string, value any, _ time.Duration) *redis.StatusCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch v := value.(type) {
	case []byte:
		f.data[key] = string(v)
	case string:
		f.data[key] = v
	default:
		f.data[key] = fmt.Sprint(v)
	}
	return redis.NewStatusResult("OK", nil)
}

func (f *fakeKV) Del(_ context.Context, keys ...string) *redis.IntCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, k := range keys {
		if _, ok := f.data[k]; ok {
			delete(f.data, k)
			n++
		}
	}
	return redis.NewIntResult(n, nil)
}

func TestProductCache_HitNullHitAndInvalidate(t *testing.T) {
	c := NewProductCache(newFakeKV(), 30*time.Second, 10*time.Second)

	// 1. 初始 Miss
	_, st, err := c.Get(context.Background(), 1)
	if err != nil || st != LookupMiss {
		t.Fatalf("expected miss, got status=%v err=%v", st, err)
	}

	// 2. Set -> Hit
	want := domain.ProductWithStock{ID: 1, SKU: "FLASH-PHONE-001", PriceCents: 499900}
	if err := c.Set(context.Background(), want); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, st, err := c.Get(context.Background(), 1)
	if err != nil || st != LookupHit || got.SKU != want.SKU {
		t.Fatalf("expected hit, got=%+v st=%v err=%v", got, st, err)
	}

	// 3. Delete -> Miss
	if err := c.Delete(context.Background(), 1); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	_, st, err = c.Get(context.Background(), 1)
	if err != nil || st != LookupMiss {
		t.Fatalf("expected miss after delete, got st=%v err=%v", st, err)
	}

	// 4. Null Cache 防穿透
	if err := c.SetNull(context.Background(), 99999); err != nil {
		t.Fatalf("SetNull failed: %v", err)
	}
	_, st, err = c.Get(context.Background(), 99999)
	if err != nil || st != LookupNullHit {
		t.Fatalf("expected null_hit, got st=%v err=%v", st, err)
	}
}

// TestRedisSeckillLua_LiveOptional 在本机启动 Docker Redis 且设置 RUN_LIVE_REDIS=1 时，
// 真实压测验证 Lua 原子预扣 0 超卖 + 重复回滚绝不膨胀库存（未开启时自动跳过，保证零依赖单测秒过）。
func TestRedisSeckillLua_LiveOptional(t *testing.T) {
	if os.Getenv("RUN_LIVE_REDIS") != "1" {
		t.Skip("set RUN_LIVE_REDIS=1 with local Docker Redis running to execute live Lua atomicity test")
	}

	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
	defer func() { _ = rdb.Close() }()
	ctx := context.Background()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping redis failed: %v", err)
	}

	const testProductID int64 = 999901
	store := NewRedisSeckillStock(rdb, time.Minute)
	if err := store.ResetStock(ctx, testProductID, 10); err != nil {
		t.Fatalf("ResetStock: %v", err)
	}
	defer func() { _ = rdb.Del(ctx, seckillStockKey(testProductID), seckillDedupKey(testProductID)) }()

	// 50 并发抢 10 件库存 -> 必须精确 10 次成功、40 次库存不足
	var okCnt, oosCnt atomic.Int64
	var wg sync.WaitGroup
	wg.Add(50)
	for i := 0; i < 50; i++ {
		i := i
		go func() {
			defer wg.Done()
			res, err := store.PreDeduct(ctx, testProductID, 1, fmt.Sprintf("live-k-%d", i))
			if err != nil {
				t.Errorf("PreDeduct err: %v", err)
				return
			}
			switch res.Code {
			case LuaCodeSucceeded:
				okCnt.Add(1)
			case LuaCodeInsufficientStock:
				oosCnt.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCnt.Load() != 10 || oosCnt.Load() != 40 {
		t.Fatalf("expected 10 ok / 40 oos, got %d / %d", okCnt.Load(), oosCnt.Load())
	}

	// 验证幂等回滚：对同一个成功幂等键连续回滚 2 次，库存只能 +1（绝不膨胀成 +2！）
	var oneWinnerKey string
	for i := 0; i < 50; i++ {
		k := fmt.Sprintf("live-k-%d", i)
		rolled, err := store.Rollback(ctx, testProductID, k)
		if err != nil {
			t.Fatalf("Rollback err: %v", err)
		}
		if rolled {
			oneWinnerKey = k
			break
		}
	}
	if oneWinnerKey == "" {
		t.Fatal("expected to roll back at least one winner key")
	}
	rolledAgain, err := store.Rollback(ctx, testProductID, oneWinnerKey)
	if err != nil || rolledAgain {
		t.Fatalf("second rollback of same key must be no-op, got rolled=%v err=%v", rolledAgain, err)
	}
	rem, _, _ := store.GetStock(ctx, testProductID)
	if rem != 1 {
		t.Fatalf("expected remaining stock == 1 after idempotent double rollback, got %d", rem)
	}
}
