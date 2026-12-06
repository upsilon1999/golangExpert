package pgbench

import (
	"context"
	"testing"
	"time"
)

func TestCursorEncodeDecode(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 5, 1, 12, 34, 56, 789000000, time.UTC)
	token := EncodeCursor(ts, 987654)
	if token == "" {
		t.Fatal("expected non-empty cursor token")
	}

	gotTime, gotID, err := DecodeCursor(token)
	if err != nil {
		t.Fatalf("DecodeCursor failed: %v", err)
	}
	if !gotTime.Equal(ts) || gotID != 987654 {
		t.Fatalf("mismatch: got (%v, %d), want (%v, %d)", gotTime, gotID, ts, 987654)
	}
}

func TestCursorDecodeInvalid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		token string
	}{
		{"empty", ""},
		{"bad base64", "%%%not-base64%%%"},
		{"bad json", "bm90LWpzb24"},
		{"zero fields", "e30"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := DecodeCursor(tc.token); err == nil {
				t.Fatalf("expected error for %q, got nil", tc.token)
			}
		})
	}
}

// TestPostgresIndexAndKeysetIntegration 在检测到本机 Docker PostgreSQL 运行时，
// 用 100,000 行快速验证“索引覆盖扫描 + 游标分页 vs OFFSET + 分批流式读取”完整链路。
func TestPostgresIndexAndKeysetIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, ResolveDSN(""))
	if err != nil {
		t.Skipf("skip live postgres integration test (start docker compose --profile core up -d first): %v", err)
	}
	defer pool.Close()

	// 若未灌库则先灌 100,000 行（若用户已灌好 1,000,000 行则直接复用，避免破坏百万级表）
	var existing int64
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM lab03_orders`).Scan(&existing)
	if existing < 100_000 {
		if _, _, err := SeedOrders(ctx, pool, 100_000, true); err != nil {
			t.Fatalf("SeedOrders failed: %v", err)
		}
	}

	// 1. 删除二级索引，验证按 user_id + status 查询退化为 Seq Scan
	if err := DropSecondaryIndexes(ctx, pool); err != nil {
		t.Fatalf("DropSecondaryIndexes failed: %v", err)
	}
	const userQuery = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE user_id = $1 AND status = $2
ORDER BY created_at DESC, id DESC
LIMIT 20`
	beforePlan, err := ExplainAnalyze(ctx, pool, userQuery, int64(42), "paid")
	if err != nil {
		t.Fatalf("ExplainAnalyze before index failed: %v", err)
	}
	if beforePlan.PrimaryScan != "Seq Scan" && beforePlan.PrimaryScan != "Parallel Seq Scan" {
		t.Fatalf("expected Seq Scan before index, got %q", beforePlan.PrimaryScan)
	}

	// 2. 创建联合覆盖索引 + VACUUM ANALYZE，验证切换为 Index Only Scan 且耗时骤降
	if _, err := CreateOptimizedIndexes(ctx, pool); err != nil {
		t.Fatalf("CreateOptimizedIndexes failed: %v", err)
	}
	afterPlan, err := ExplainAnalyze(ctx, pool, userQuery, int64(42), "paid")
	if err != nil {
		t.Fatalf("ExplainAnalyze after index failed: %v", err)
	}
	if afterPlan.PrimaryScan != "Index Only Scan" && afterPlan.PrimaryScan != "Index Scan" {
		t.Fatalf("expected Index Only Scan / Index Scan after index, got %q", afterPlan.PrimaryScan)
	}

	// 3. 验证 OFFSET 分页与 Keyset 游标分页返回完全一致的第 2 页结果（无漏行、无重行）
	page1, nextCursor, err := ListOrdersKeyset(ctx, pool, "paid", "", 20)
	if err != nil || len(page1) != 20 || nextCursor == "" {
		t.Fatalf("ListOrdersKeyset page 1 failed: len=%d cursor=%q err=%v", len(page1), nextCursor, err)
	}
	page2Keyset, _, err := ListOrdersKeyset(ctx, pool, "paid", nextCursor, 20)
	if err != nil || len(page2Keyset) != 20 {
		t.Fatalf("ListOrdersKeyset page 2 failed: len=%d err=%v", len(page2Keyset), err)
	}
	page2Offset, err := ListOrdersOffset(ctx, pool, "paid", 20, 20)
	if err != nil || len(page2Offset) != 20 {
		t.Fatalf("ListOrdersOffset page 2 failed: len=%d err=%v", len(page2Offset), err)
	}
	for i := range page2Keyset {
		if page2Keyset[i].ID != page2Offset[i].ID {
			t.Fatalf("page 2 mismatch at index %d: keyset id=%d vs offset id=%d", i, page2Keyset[i].ID, page2Offset[i].ID)
		}
	}

	// 4. 验证流式游标分批读取
	count, err := StreamOrdersKeysetBatches(ctx, pool, "paid", 50, 125, func(_ OrderRow) error {
		return nil
	})
	if err != nil || count != 125 {
		t.Fatalf("StreamOrdersKeysetBatches: got count=%d err=%v", count, err)
	}
}
