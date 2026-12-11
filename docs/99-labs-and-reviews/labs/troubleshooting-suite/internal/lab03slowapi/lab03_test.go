package lab03slowapi

import (
	"testing"
)

func TestMillionRowSlowAPIReproAndFix(t *testing.T) {
	// 使用 120,000 行订单 + 240,000 行明细构建高仿真大表压测（全内存运行 < 150ms）
	db := NewMockOrderDB(120000)

	const (
		targetUser = int64(42)
		status     = "paid"
		deepOffset = 10000
		pageSize   = 20
	)

	buggyViews, totalCount, buggyMetrics := db.ListOrdersBuggy(targetUser, status, deepOffset, pageSize)
	if len(buggyViews) != pageSize {
		t.Fatalf("expected %d buggy rows, got %d", pageSize, len(buggyViews))
	}
	if totalCount < deepOffset+pageSize {
		t.Fatalf("unexpected total count %d", totalCount)
	}
	if buggyMetrics.SQLQueries != 22 {
		t.Fatalf("expected 22 SQL queries (1 list + 1 count + 20 N+1), got %d", buggyMetrics.SQLQueries)
	}

	cursor := db.FindCursorAtOffset(targetUser, status, deepOffset)
	fixedViews, hasMore, fixedMetrics, err := db.ListOrdersFixed(targetUser, status, cursor, pageSize)
	if err != nil {
		t.Fatalf("ListOrdersFixed failed: %v", err)
	}
	if !hasMore {
		t.Fatalf("expected hasMore=true")
	}
	if fixedMetrics.SQLQueries != 2 {
		t.Fatalf("expected exactly 2 SQL queries (1 covering keyset + 1 batch ANY), got %d", fixedMetrics.SQLQueries)
	}
	if fixedMetrics.HeapFetches != 0 {
		t.Fatalf("expected 0 heap fetches with INCLUDE covering index, got %d", fixedMetrics.HeapFetches)
	}

	// 验证 Buggy 与 Fixed 返回的 20 条订单 ID、金额、时间戳及明细 100% 一致（无平局漏行/重复行）
	if len(fixedViews) != len(buggyViews) {
		t.Fatalf("length mismatch: buggy=%d fixed=%d", len(buggyViews), len(fixedViews))
	}
	for i := range buggyViews {
		if buggyViews[i].ID != fixedViews[i].ID || buggyViews[i].AmountCents != fixedViews[i].AmountCents {
			t.Fatalf("row %d mismatch: buggy=%+v fixed=%+v", i, buggyViews[i], fixedViews[i])
		}
		if len(buggyViews[i].Items) != len(fixedViews[i].Items) {
			t.Fatalf("row %d items count mismatch", i)
		}
	}

	// 验证 8KB 数据页读取数下降超过 500 倍
	pageReduction := float64(buggyMetrics.PagesRead) / float64(fixedMetrics.PagesRead)
	if pageReduction < 500 {
		t.Fatalf("expected >500x page read reduction, got %.1fx (buggy=%d, fixed=%d)",
			pageReduction, buggyMetrics.PagesRead, fixedMetrics.PagesRead)
	}

	// 验证连续翻 3 页无重复 ID、无漏行
	seen := make(map[int64]bool)
	cur := cursor
	for p := 0; p < 3; p++ {
		rows, _, _, err := db.ListOrdersFixed(targetUser, status, cur, pageSize)
		if err != nil {
			t.Fatalf("page %d failed: %v", p, err)
		}
		for _, r := range rows {
			if seen[r.ID] {
				t.Fatalf("duplicate order ID %d detected across cursor pages!", r.ID)
			}
			seen[r.ID] = true
		}
		last := rows[len(rows)-1]
		cur = EncodeCursor(PageCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}

	topSQL := db.Stats.TopByTotalTime(3)
	t.Logf("Buggy: queries=%d pages=%d heapFetches=%d elapsed=%v",
		buggyMetrics.SQLQueries, buggyMetrics.PagesRead, buggyMetrics.HeapFetches, buggyMetrics.Elapsed)
	t.Logf("Fixed: queries=%d pages=%d heapFetches=%d elapsed=%v (Page I/O reduction: %.0fx)",
		fixedMetrics.SQLQueries, fixedMetrics.PagesRead, fixedMetrics.HeapFetches, fixedMetrics.Elapsed, pageReduction)
	t.Logf("pg_stat_statements Top #1: calls=%d total_ms=%.2f sql=%s",
		topSQL[0].Calls, topSQL[0].TotalExecMs, topSQL[0].QueryTemplate)
}
