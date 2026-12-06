package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingProductStore 模拟带真实 I/O 延迟的数据库，并精确统计被击中的次数。
type countingProductStore struct {
	mu       sync.RWMutex
	products map[int64]Product
	dbDelay  time.Duration
	hits     atomic.Int64
}

func newCountingStore(delay time.Duration) *countingProductStore {
	return &countingProductStore{
		products: map[int64]Product{
			1001: {ID: 1001, SKU: "SKU-FLASH-01", Name: "RTX 5090 限量版", PriceCents: 1599900},
		},
		dbDelay: delay,
	}
}

func (s *countingProductStore) GetProduct(ctx context.Context, id int64) (*Product, error) {
	s.hits.Add(1)
	if s.dbDelay > 0 {
		select {
		case <-time.After(s.dbDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.RLock()
	p, ok := s.products[id]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return &p, nil
}

func (s *countingProductStore) UpdateProductPrice(_ context.Context, id int64, priceCents int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.products[id]
	if !ok {
		return ErrNotFound
	}
	p.PriceCents = priceCents
	s.products[id] = p
	return nil
}

func TestCachePenetrationProtection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// 1. 裸 Cache-Aside：查询 100 次不存在的 ID，100 次全部穿透直打 DB！
	naiveStore := newCountingStore(0)
	naiveSvc := NewProductService(NewMemoryKVStore(), naiveStore, "test:naive")
	for i := 0; i < 100; i++ {
		_, err := naiveSvc.GetProductNaive(ctx, -999)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	}
	if naiveStore.hits.Load() != 100 {
		t.Fatalf("expected 100 DB hits in naive mode, got %d", naiveStore.hits.Load())
	}

	// 2. 防穿透保护：首次回源写空值占位符 "__NULL__"，后 99 次全部在缓存层拦截！
	protStore := newCountingStore(0)
	protSvc := NewProductService(NewMemoryKVStore(), protStore, "test:prot")
	for i := 0; i < 100; i++ {
		_, err := protSvc.GetProductProtected(ctx, -999)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	}
	if protStore.hits.Load() != 1 {
		t.Fatalf("expected only 1 DB hit with null-sentinel protection, got %d", protStore.hits.Load())
	}
}

func TestCacheBreakdownSingleflight(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const concurrency = 100

	// 1. 裸 Cache-Aside：100 并发同时未命中，引发惊群直打 DB
	naiveStore := newCountingStore(25 * time.Millisecond)
	naiveSvc := NewProductService(NewMemoryKVStore(), naiveStore, "test:naive:bd")
	runConcurrentGets(t, concurrency, func() {
		p, err := naiveSvc.GetProductNaive(ctx, 1001)
		if err != nil || p.ID != 1001 {
			t.Errorf("naive get failed: p=%v err=%v", p, err)
		}
	})
	if naiveStore.hits.Load() < 50 {
		t.Fatalf("expected massive DB stampede in naive mode, got only %d hits", naiveStore.hits.Load())
	}

	// 2. singleflight 防击穿：100 并发全部合并为 1 次 DB 回源！
	protStore := newCountingStore(25 * time.Millisecond)
	protSvc := NewProductService(NewMemoryKVStore(), protStore, "test:prot:bd")
	runConcurrentGets(t, concurrency, func() {
		p, err := protSvc.GetProductProtected(ctx, 1001)
		if err != nil || p.ID != 1001 {
			t.Errorf("protected get failed: p=%v err=%v", p, err)
		}
		// 故意修改返回结构体字段，配合 -race 验证没有跨协程共享可变指针！
		p.PriceCents += 1
	})
	if protStore.hits.Load() != 1 {
		t.Fatalf("expected exactly 1 DB hit with singleflight, got %d", protStore.hits.Load())
	}
}

func TestCacheAsideUpdateInvalidatesCache(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newCountingStore(0)
	svc := NewProductService(NewMemoryKVStore(), store, "test:update")

	p1, err := svc.GetProductProtected(ctx, 1001)
	if err != nil || p1.PriceCents != 1599900 {
		t.Fatalf("initial get failed: %v %v", p1, err)
	}
	if err := svc.UpdateProductPrice(ctx, 1001, 1499900); err != nil {
		t.Fatalf("UpdateProductPrice failed: %v", err)
	}
	p2, err := svc.GetProductProtected(ctx, 1001)
	if err != nil || p2.PriceCents != 1499900 {
		t.Fatalf("expected updated price 1499900 after cache invalidation, got %v (err=%v)", p2, err)
	}
}

func TestWithTTLJitterRange(t *testing.T) {
	t.Parallel()

	base := 5 * time.Minute
	jitter := 60 * time.Second
	seen := make(map[time.Duration]struct{})
	for i := 0; i < 50; i++ {
		d := WithTTLJitter(base, jitter)
		if d < base || d > base+jitter {
			t.Fatalf("jitter out of range: got %v, want [%v, %v]", d, base, base+jitter)
		}
		seen[d] = struct{}{}
	}
	if len(seen) < 10 {
		t.Fatalf("expected dispersed TTL values, got only %d unique values", len(seen))
	}
}

func TestLiveRedisIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rdb, err := NewRedisClient(ctx, ResolveRedisAddr(""))
	if err != nil {
		t.Skipf("skip live redis integration test: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	prefix := fmt.Sprintf("lab03:test:%d", time.Now().UnixNano())
	kv := NewRedisKVStore(rdb)
	store := newCountingStore(15 * time.Millisecond)
	svc := NewProductService(kv, store, prefix)

	t.Cleanup(func() {
		_ = rdb.Del(context.Background(), prefix+":1001", prefix+":-888").Err()
	})

	// 1. 真实 Redis 验证防穿透
	for i := 0; i < 20; i++ {
		_, err := svc.GetProductProtected(ctx, -888)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	}
	if store.hits.Load() != 1 {
		t.Fatalf("expected 1 DB hit with live Redis null sentinel, got %d", store.hits.Load())
	}

	// 2. 真实 Redis 验证防击穿
	store.hits.Store(0)
	runConcurrentGets(t, 50, func() {
		p, err := svc.GetProductProtected(ctx, 1001)
		if err != nil || p.ID != 1001 {
			t.Errorf("live redis get failed: %v %v", p, err)
		}
	})
	if store.hits.Load() != 1 {
		t.Fatalf("expected 1 DB hit with live Redis singleflight, got %d", store.hits.Load())
	}
}

func runConcurrentGets(t *testing.T, n int, fn func()) {
	t.Helper()
	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			fn()
		}()
	}
	close(startCh)
	wg.Wait()
}
