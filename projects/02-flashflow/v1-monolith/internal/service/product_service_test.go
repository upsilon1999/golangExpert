package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"example.com/flashflow-v1/internal/cache"
	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
)

type spyProductCache struct {
	items     map[int64]domain.ProductWithStock
	nulls     map[int64]bool
	failGet   bool
	setCalls  int
	nullCalls int
}

func newSpyProductCache() *spyProductCache {
	return &spyProductCache{
		items: make(map[int64]domain.ProductWithStock),
		nulls: make(map[int64]bool),
	}
}

func (s *spyProductCache) Get(_ context.Context, id int64) (domain.ProductWithStock, cache.LookupStatus, error) {
	if s.failGet {
		return domain.ProductWithStock{}, cache.LookupMiss, errors.New("redis connection refused")
	}
	if s.nulls[id] {
		return domain.ProductWithStock{}, cache.LookupNullHit, nil
	}
	if item, ok := s.items[id]; ok {
		return item, cache.LookupHit, nil
	}
	return domain.ProductWithStock{}, cache.LookupMiss, nil
}

func (s *spyProductCache) Set(_ context.Context, item domain.ProductWithStock) error {
	s.setCalls++
	s.items[item.ID] = item
	return nil
}

func (s *spyProductCache) SetNull(_ context.Context, id int64) error {
	s.nullCalls++
	s.nulls[id] = true
	return nil
}

func (s *spyProductCache) Delete(_ context.Context, id int64) error {
	delete(s.items, id)
	delete(s.nulls, id)
	return nil
}

type countingProductStore struct {
	*fakeStore
	dbGetCalls int
	cursorRows []sqlc.ListActiveProductsCursorRow
}

func (c *countingProductStore) Queries() sqlc.Querier { return c }

func (c *countingProductStore) GetProductWithInventory(ctx context.Context, id int64) (sqlc.GetProductWithInventoryRow, error) {
	c.dbGetCalls++
	return c.fakeStore.GetProductWithInventory(ctx, id)
}

func (c *countingProductStore) ListActiveProductsCursor(_ context.Context, arg sqlc.ListActiveProductsCursorParams) ([]sqlc.ListActiveProductsCursorRow, error) {
	out := make([]sqlc.ListActiveProductsCursorRow, 0, arg.Limit)
	for _, r := range c.cursorRows {
		if arg.CursorID == 0 || r.ID < arg.CursorID {
			out = append(out, r)
			if int32(len(out)) >= arg.Limit {
				break
			}
		}
	}
	return out, nil
}

func TestProductServiceCacheAsidePenetrationAndDegradation(t *testing.T) {
	ctx := context.Background()
	st := &countingProductStore{fakeStore: newFakeStore()}
	c := newSpyProductCache()
	svc := NewProductService(st, c, metrics.New(nil), nil)

	// 1. 首次查询未命中缓存 -> 回源查 DB 1 次并回填缓存
	item, err := svc.GetByID(ctx, 1)
	if err != nil || item.ID != 1 {
		t.Fatalf("first GetByID failed: item=%+v err=%v", item, err)
	}
	if st.dbGetCalls != 1 || c.setCalls != 1 {
		t.Fatalf("expected 1 db call & 1 cache set, got db=%d set=%d", st.dbGetCalls, c.setCalls)
	}

	// 2. 第二次查询直接命中缓存 -> 不再打数据库（dbGetCalls 保持为 1）
	if _, err := svc.GetByID(ctx, 1); err != nil {
		t.Fatalf("second GetByID failed: %v", err)
	}
	if st.dbGetCalls != 1 {
		t.Fatalf("expected cache hit with 0 extra db calls, got db=%d", st.dbGetCalls)
	}

	// 3. 缓存穿透防御：查不存在的商品 999999 -> 第 1 次查 DB 并写入 Null Cache，第 2 次直接拦截不打 DB！
	if _, err := svc.GetByID(ctx, 999999); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("expected ErrProductNotFound, got %v", err)
	}
	if c.nullCalls != 1 || st.dbGetCalls != 2 {
		t.Fatalf("expected null cache write & 2 total db calls, got null=%d db=%d", c.nullCalls, st.dbGetCalls)
	}
	if _, err := svc.GetByID(ctx, 999999); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("expected ErrProductNotFound from null cache, got %v", err)
	}
	if st.dbGetCalls != 2 {
		t.Fatalf("expected null cache to shield DB, got db=%d", st.dbGetCalls)
	}

	// 4. Redis 故障优雅降级：缓存报错时不返回 500，自动降级直查数据库
	c.failGet = true
	if got, err := svc.GetByID(ctx, 1); err != nil || got.ID != 1 {
		t.Fatalf("expected graceful fallback to DB when redis errors, got=%+v err=%v", got, err)
	}
	if st.dbGetCalls != 3 {
		t.Fatalf("expected fallback DB call (total 3), got %d", st.dbGetCalls)
	}
}

func TestProductServiceCursorPagination(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	st := &countingProductStore{
		fakeStore: newFakeStore(),
		cursorRows: []sqlc.ListActiveProductsCursorRow{
			{ID: 5, Sku: "S5", Name: "P5", PriceCents: 100, Status: "active", CreatedAt: now, UpdatedAt: now},
			{ID: 4, Sku: "S4", Name: "P4", PriceCents: 100, Status: "active", CreatedAt: now, UpdatedAt: now},
			{ID: 3, Sku: "S3", Name: "P3", PriceCents: 100, Status: "active", CreatedAt: now, UpdatedAt: now},
		},
	}
	svc := NewProductService(st, nil, nil, nil)

	// 第一页 limit=2：应返回 ID 5, 4，HasMore=true，NextCursor=4
	p1, err := svc.ListCursor(ctx, 0, 2)
	if err != nil {
		t.Fatalf("page 1 failed: %v", err)
	}
	if len(p1.Items) != 2 || !p1.HasMore || p1.NextCursor != 4 {
		t.Fatalf("unexpected page 1: %+v", p1)
	}

	// 第二页 cursor=4, limit=2：应返回 ID 3，HasMore=false，NextCursor=0
	p2, err := svc.ListCursor(ctx, p1.NextCursor, 2)
	if err != nil {
		t.Fatalf("page 2 failed: %v", err)
	}
	if len(p2.Items) != 1 || p2.Items[0].ID != 3 || p2.HasMore || p2.NextCursor != 0 {
		t.Fatalf("unexpected page 2: %+v", p2)
	}
}
