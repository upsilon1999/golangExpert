package cache

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v1/internal/domain"
)

type fakeKV struct {
	mu   sync.Mutex
	data map[string]string
}

func newFakeKV() *fakeKV {
	return &fakeKV{data: make(map[string]string)}
}

func (f *fakeKV) Get(ctx context.Context, key string) *redis.StringCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.data[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(v, nil)
}

func (f *fakeKV) Set(ctx context.Context, key string, value any, _ time.Duration) *redis.StatusCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch v := value.(type) {
	case string:
		f.data[key] = v
	case []byte:
		f.data[key] = string(v)
	}
	return redis.NewStatusResult("OK", nil)
}

func (f *fakeKV) Del(ctx context.Context, keys ...string) *redis.IntCmd {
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

func TestProductCacheLifecycle(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	c := NewProductCache(kv, 60*time.Second, 15*time.Second)

	// 1. 初始未命中
	if _, status, err := c.Get(ctx, 1); err != nil || status != LookupMiss {
		t.Fatalf("expected miss, got status=%v err=%v", status, err)
	}

	// 2. 写入商品并命中
	want := domain.ProductWithStock{ID: 1, SKU: "FLASH-001", Name: "Phone", PriceCents: 499900, AvailableStock: 50}
	if err := c.Set(ctx, want); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, status, err := c.Get(ctx, 1)
	if err != nil || status != LookupHit {
		t.Fatalf("expected hit, got status=%v err=%v", status, err)
	}
	if got.SKU != want.SKU || got.AvailableStock != want.AvailableStock {
		t.Fatalf("cached mismatch: got=%+v want=%+v", got, want)
	}

	// 3. 写后主动失效
	if err := c.Delete(ctx, 1); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, status, err := c.Get(ctx, 1); err != nil || status != LookupMiss {
		t.Fatalf("expected miss after delete, got status=%v err=%v", status, err)
	}

	// 4. 防缓存穿透空值占位符命中
	if err := c.SetNull(ctx, 999999); err != nil {
		t.Fatalf("SetNull failed: %v", err)
	}
	if _, status, err := c.Get(ctx, 999999); err != nil || status != LookupNullHit {
		t.Fatalf("expected null hit, got status=%v err=%v", status, err)
	}
}
