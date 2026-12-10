package ratelimit

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestMemoryLimiterReserveReconcileAndNoCrossPollution(t *testing.T) {
	lim := NewMemoryLimiter()
	fixedNow := time.Unix(1_700_000_010, 0)
	lim.SetClock(func() time.Time { return fixedNow })

	policy := domain.QuotaPolicy{RPM: 2, TPM: 500}
	ctx := context.Background()

	// 1. 第一次预扣 400 tokens（成功，剩余 RPM=1, TPM=100）
	d1, err := lim.Reserve(ctx, "t1", 400, policy)
	if err != nil || !d1.Allowed || d1.RemainingRPM != 1 || d1.RemainingTPM != 100 {
		t.Fatalf("unexpected d1: %+v err=%v", d1, err)
	}

	// 2. 第二次预扣 200 tokens -> 应因 TPM 超限被拒，且绝不能偷偷消耗 RPM！
	d2, err := lim.Reserve(ctx, "t1", 200, policy)
	if err != nil || d2.Allowed || d2.Reason != "tpm_exceeded" || d2.RemainingRPM != 1 {
		t.Fatalf("expected tpm_exceeded without polluting RPM; got %+v err=%v", d2, err)
	}

	// 3. 流结束后回补 d1：实际仅用 50 tokens，退还 350 tokens -> 剩余 TPM 恢复为 450
	if err := lim.Reconcile(ctx, d1.Reservation, 50); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	// 4. 再次预扣 200 tokens -> 现在应当放行，剩余 RPM=0, TPM=250
	d3, err := lim.Reserve(ctx, "t1", 200, policy)
	if err != nil || !d3.Allowed || d3.RemainingRPM != 0 || d3.RemainingTPM != 250 {
		t.Fatalf("expected d3 allowed after reconcile; got %+v err=%v", d3, err)
	}

	// 5. 第三次请求 -> 应命中 rpm_exceeded
	d4, err := lim.Reserve(ctx, "t1", 10, policy)
	if err != nil || d4.Allowed || d4.Reason != "rpm_exceeded" {
		t.Fatalf("expected rpm_exceeded; got %+v err=%v", d4, err)
	}
}

func TestMemoryLimiterConcurrentRaceSafety(t *testing.T) {
	lim := NewMemoryLimiter()
	policy := domain.QuotaPolicy{RPM: 20, TPM: 2000}
	var allowed atomic.Int64

	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := lim.Reserve(context.Background(), "t-race", 100, policy)
			if err != nil {
				t.Errorf("reserve err: %v", err)
				return
			}
			if d.Allowed {
				allowed.Add(1)
				_ = lim.Reconcile(context.Background(), d.Reservation, 40)
			}
		}()
	}
	wg.Wait()

	if allowed.Load() != 20 {
		t.Fatalf("expected exactly 20 allowed by RPM=20, got %d", allowed.Load())
	}
}

// TestRedisLuaLimiterIntegration 在本机 Redis (:6379) 在线时端到端验证双 Lua 原子脚本。
func TestRedisLuaLimiterIntegration(t *testing.T) {
	addr := os.Getenv("AETHERGATE_REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 1 * time.Second})
	defer rdb.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("Redis not reachable locally, skipping Lua integration test: %v", err)
	}

	prefix := "aethergate:test:" + uuid.NewString()[:8]
	lim := NewRedisLimiter(rdb, prefix)
	policy := domain.QuotaPolicy{RPM: 2, TPM: 500}

	d1, err := lim.Reserve(ctx, "tenant-lua", 400, policy)
	if err != nil || !d1.Allowed || d1.RemainingRPM != 1 || d1.RemainingTPM != 100 {
		t.Fatalf("unexpected lua d1: %+v err=%v", d1, err)
	}
	// TPM 超限绝不污染 RPM
	d2, err := lim.Reserve(ctx, "tenant-lua", 200, policy)
	if err != nil || d2.Allowed || d2.Reason != "tpm_exceeded" || d2.RemainingRPM != 1 {
		t.Fatalf("expected lua tpm_exceeded without RPM pollution: %+v err=%v", d2, err)
	}
	// Reconcile 退还 350 tokens 后应放行
	if err := lim.Reconcile(ctx, d1.Reservation, 50); err != nil {
		t.Fatalf("lua reconcile failed: %v", err)
	}
	d3, err := lim.Reserve(ctx, "tenant-lua", 200, policy)
	if err != nil || !d3.Allowed || d3.RemainingRPM != 0 || d3.RemainingTPM != 250 {
		t.Fatalf("expected lua d3 allowed after reconcile: %+v err=%v", d3, err)
	}
}
