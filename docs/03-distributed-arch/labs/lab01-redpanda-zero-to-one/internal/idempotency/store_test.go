package idempotency_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/idempotency"
)

func TestMemoryStore_ConcurrentClaim(t *testing.T) {
	store := idempotency.NewMemoryStore()
	runConcurrentClaimSuite(t, store, "evt:order-1001:created")
}

func TestFileStore_ConcurrentAndCrossInstanceClaim(t *testing.T) {
	dir := t.TempDir()

	// 模拟进程 A 与进程 B 各自初始化指向同一个共享目录的 FileStore
	storeA, err := idempotency.NewFileStore(dir)
	if err != nil {
		t.Fatalf("new file store A: %v", err)
	}
	storeB, err := idempotency.NewFileStore(dir)
	if err != nil {
		t.Fatalf("new file store B: %v", err)
	}

	const eventID = "evt:order-2002:paid" // 刻意包含 Windows 非法文件名字符 ":" 验证哈希转义

	ctx := context.Background()
	claimed, err := storeA.TryClaim(ctx, eventID)
	if err != nil || !claimed {
		t.Fatalf("expected storeA first claim success, got claimed=%v err=%v", claimed, err)
	}

	// 模拟 Rebalance 后由另一个进程 B 收到重复消息：必须被拦截！
	claimedB, err := storeB.TryClaim(ctx, eventID)
	if err != nil {
		t.Fatalf("storeB try claim error: %v", err)
	}
	if claimedB {
		t.Fatalf("expected storeB duplicate claim to be rejected, but got claimed=true")
	}

	// 验证 Release 释放后可重新占领（用于业务失败回滚场景）
	if err := storeA.Release(ctx, eventID); err != nil {
		t.Fatalf("release failed: %v", err)
	}
	claimedAfterRelease, err := storeB.TryClaim(ctx, eventID)
	if err != nil || !claimedAfterRelease {
		t.Fatalf("expected claim after release to succeed, got claimed=%v err=%v", claimedAfterRelease, err)
	}

	// 再验证高并发下严格只有一个协程能抢到同一个新事件
	runConcurrentClaimSuite(t, storeA, "evt:concurrent:9999")
}

func runConcurrentClaimSuite(t *testing.T, store idempotency.Store, eventID string) {
	t.Helper()

	const workers = 32
	var winners atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := store.TryClaim(context.Background(), eventID)
			if err != nil {
				t.Errorf("unexpected error on TryClaim: %v", err)
				return
			}
			if ok {
				winners.Add(1)
			}
		}()
	}

	close(start)
	wg.Wait()

	if got := winners.Load(); got != 1 {
		t.Fatalf("expected exactly 1 winner out of %d concurrent claims, got %d", workers, got)
	}
}
