package billing

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
)

func TestAsyncLedgerConcurrentEnqueueIdempotencyAndGracefulDrain(t *testing.T) {
	store := memrepo.NewStore()
	ledger := NewAsyncLedger(store, nil, nil, 128, 10, 20*time.Millisecond)

	var wg sync.WaitGroup
	// 并发写入 50 条唯一账单 + 10 条重复 RequestID（验证幂等去重）
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ok := ledger.Enqueue(domain.UsageRecord{
				RequestID:        fmt.Sprintf("req-%d", id),
				TenantID:         "tenant-demo",
				Endpoint:         "/v1/chat/completions",
				Model:            "gpt-4o-mini",
				Provider:         "mock-primary",
				PromptTokens:     10,
				CompletionTokens: 20,
				TotalTokens:      30,
				CostMicroUSD:     14,
				StatusCode:       200,
			})
			if !ok {
				t.Errorf("expected enqueue success for req-%d", id)
			}
		}(i)
	}
	wg.Wait()

	// 重放前 10 条（幂等去重后落库总数仍应为 50）
	for i := 0; i < 10; i++ {
		ledger.Enqueue(domain.UsageRecord{
			RequestID:    fmt.Sprintf("req-%d", i),
			TenantID:     "tenant-demo",
			CostMicroUSD: 14,
		})
	}

	// 优雅停机：Close 必须等待所有缓冲记录刷盘完毕
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ledger.Close(ctx); err != nil {
		t.Fatalf("close failed: %v", err)
	}

	// 关闭后再次 Enqueue 必须返回 false 且不 panic！
	if ledger.Enqueue(domain.UsageRecord{RequestID: "after-close"}) {
		t.Fatalf("expected enqueue after close to return false")
	}

	sum, err := store.SummarizeUsage(context.Background(), "tenant-demo")
	if err != nil {
		t.Fatalf("summarize failed: %v", err)
	}
	if sum.TotalRequests != 50 {
		t.Fatalf("expected 50 deduplicated records, got %d", sum.TotalRequests)
	}
	if sum.TotalCostMicroUSD != 50*14 {
		t.Fatalf("expected exact integer MicroUSD=%d, got %d", 50*14, sum.TotalCostMicroUSD)
	}
}
