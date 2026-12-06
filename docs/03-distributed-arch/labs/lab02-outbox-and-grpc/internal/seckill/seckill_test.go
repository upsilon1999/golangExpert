package seckill

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNaiveDeductCausesOverselling(t *testing.T) {
	sim := NewLocalSimulator()
	const initialStock = 10
	const workers = 60
	sim.InitStock("SKU-NAIVE", initialStock)

	var wg sync.WaitGroup
	var succeeded atomic.Int64
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if sim.DeductNaive("SKU-NAIVE", 1) {
				succeeded.Add(1)
			}
		}()
	}

	close(start)
	wg.Wait()

	finalStock := sim.Stock("SKU-NAIVE")
	t.Logf("[反面教材复现] 初始库存=%d, 并发=%d -> 成功下单=%d, 剩余库存=%d (明显超卖!)",
		initialStock, workers, succeeded.Load(), finalStock)

	if succeeded.Load() <= initialStock && finalStock >= 0 {
		t.Fatalf("expected naive non-atomic deduction to oversell under concurrency, got succeeded=%d stock=%d",
			succeeded.Load(), finalStock)
	}
}

func TestAtomicLuaSeckillZeroOversellAndOnePerUser(t *testing.T) {
	sim := NewLocalSimulator()
	const initialStock = 20
	const uniqueUsers = 100
	const attemptsPerUser = 3 // 模拟每个用户手抖连点 3 次
	sim.InitStock("SKU-FLASH", initialStock)

	var wg sync.WaitGroup
	var succeeded atomic.Int64
	var dupRejected atomic.Int64
	var outOfStock atomic.Int64
	start := make(chan struct{})

	for u := 0; u < uniqueUsers; u++ {
		userID := fmt.Sprintf("user-%03d", u)
		for a := 0; a < attemptsPerUser; a++ {
			wg.Add(1)
			go func(uid string) {
				defer wg.Done()
				<-start
				switch sim.DeductAtomicLua("SKU-FLASH", uid, 1) {
				case CodeSuccess:
					succeeded.Add(1)
				case CodeDuplicateUser:
					dupRejected.Add(1)
				case CodeInsufficient:
					outOfStock.Add(1)
				}
			}(userID)
		}
	}

	close(start)
	wg.Wait()

	finalStock := sim.Stock("SKU-FLASH")
	t.Logf("[Lua 原子预扣] 初始=%d, 总请求=%d -> 成功=%d, 防重拦截=%d, 无货拦截=%d, 剩余=%d",
		initialStock, uniqueUsers*attemptsPerUser, succeeded.Load(), dupRejected.Load(), outOfStock.Load(), finalStock)

	if succeeded.Load() != initialStock {
		t.Fatalf("want exact %d succeeded orders, got %d", initialStock, succeeded.Load())
	}
	if finalStock != 0 {
		t.Fatalf("want final stock 0, got %d", finalStock)
	}

	// 验证补偿回补幂等性：同一用户连续回补 2 次，库存只能加回 1 次
	if !sim.RollbackAtomicLua("SKU-FLASH", "user-000", 1) {
		// 找一个确实抢到单的用户验证
		for u := 0; u < uniqueUsers; u++ {
			uid := fmt.Sprintf("user-%03d", u)
			if sim.RollbackAtomicLua("SKU-FLASH", uid, 1) {
				if sim.RollbackAtomicLua("SKU-FLASH", uid, 1) {
					t.Fatalf("second rollback for %s must be idempotent no-op", uid)
				}
				break
			}
		}
	}
	if got := sim.Stock("SKU-FLASH"); got != 1 {
		t.Fatalf("want stock=1 after idempotent rollback, got %d", got)
	}
}

func TestDistributedLockTokenPreventsDeletingOthersLock(t *testing.T) {
	sim := NewLocalSimulator()
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// 1. Worker A 获取锁，TTL = 5s
	if !sim.TryLock("lock:order:1001", "token-A", 5*time.Second, t0) {
		t.Fatal("worker A should acquire lock")
	}

	// 2. Worker A 发生 GC STW 或慢 SQL，耗时 7s（锁已于 t0+5s 过期！）
	tExpire := t0.Add(6 * time.Second)

	// 3. Worker B 在 t0+6s 合法抢到新锁
	if !sim.TryLock("lock:order:1001", "token-B", 5*time.Second, tExpire) {
		t.Fatal("worker B should acquire lock after A expired")
	}

	// 4. Worker A 在 t0+7s 执行完毕，尝试使用 Lua 校验 Token 解锁 -> 必须被拒绝，不能误删 B 的锁！
	tWake := t0.Add(7 * time.Second)
	if sim.UnlockSafeLua("lock:order:1001", "token-A", tWake) {
		t.Fatal("worker A must NOT delete worker B's lock")
	}
	if holder := sim.LockHolder("lock:order:1001", tWake); holder != "token-B" {
		t.Fatalf("expected lock still held by token-B, got %q", holder)
	}

	// 5. 对照反面教材：如果 A 直接调用 UnlockNaive(DEL)，B 的锁瞬间被误删，C 趁虚而入造成并发事故！
	sim.UnlockNaive("lock:order:1001")
	if holder := sim.LockHolder("lock:order:1001", tWake); holder != "" {
		t.Fatalf("expected naive unlock to mistakenly wipe B's lock, got %q", holder)
	}
}
