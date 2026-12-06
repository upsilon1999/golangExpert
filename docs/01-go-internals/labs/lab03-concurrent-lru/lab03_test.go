package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

// TestBuggyLRU_ReproduceDataRace 是专门用于教学演示的故障复现测试：
//   - 默认执行 `go test -race ./...` 时跳过，保证正常 CI 绿灯；
//   - 当你执行 `$env:RUN_BUGGY_RACE="1"; go test -v -race -run TestBuggyLRU_ReproduceDataRace ./...` 时，
//     会亲眼看到 Go 竞态检测器当场抓出 BuggyLRU.Get() 误用 RLock 修改双向链表引发的 WARNING: DATA RACE！
func TestBuggyLRU_ReproduceDataRace(t *testing.T) {
	if os.Getenv("RUN_BUGGY_RACE") != "1" {
		t.Skip(`提示：设置 $env:RUN_BUGGY_RACE="1" 后用 -race 运行本测试，亲眼观察并发 LRU 的 RLock 数据竞态报警！`)
	}

	lru := NewBuggyLRU[string, int](16)
	lru.Put("hot-a", 1)
	lru.Put("hot-b", 2)

	// 启动 4 个协程同时调用 Get()：因为 Get() 错误使用了 RLock() 却去改双向链表与 hits，
	// 在 -race 模式下稳定触发竞态检测失败！
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if (id+i)%2 == 0 {
					lru.Get("hot-a")
				} else {
					lru.Get("hot-b")
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestSafeLRU_EvictionOrderAndTTL(t *testing.T) {
	c := NewSafeLRU[string, int](2)
	c.Put("a", 1)
	c.Put("b", 2)

	// 访问 "a" 后，"a" 变为最新热点，"b" 变为最久未用
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("expected a=1, got (%d, %v)", v, ok)
	}

	// 插入 "c"，应淘汰 "b" 而保留 "a"
	c.Put("c", 3)
	if _, ok := c.Get("b"); ok {
		t.Fatal("expected 'b' to be evicted as least recently used")
	}
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("expected 'a' to survive eviction, got (%d, %v)", v, ok)
	}

	// 测试 TTL 过期与懒删除
	c.PutWithTTL("temp", 99, 25*time.Millisecond)
	if v, ok := c.Get("temp"); !ok || v != 99 {
		t.Fatalf("expected temp=99 before expiry, got (%d, %v)", v, ok)
	}
	time.Sleep(40 * time.Millisecond)
	if _, ok := c.Get("temp"); ok {
		t.Fatal("expected 'temp' to be expired and removed on Get")
	}
}

func TestSafeLRU_ConcurrentStressAndJanitorNoLeak(t *testing.T) {
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	cache := NewSafeLRU[string, int](64)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := cache.StartJanitor(ctx, 10*time.Millisecond)

	// 32 协程高并发交叉读写 + TTL 写入 + 主动过期扫描，在 -race 下必须 0 竞态通过！
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		workerID := g
		go func() {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				key := fmt.Sprintf("k-%d", (workerID*7+i)%100)
				switch i % 4 {
				case 0:
					cache.Put(key, i)
				case 1:
					cache.PutWithTTL(key, i, 15*time.Millisecond)
				case 2:
					cache.Get(key)
				case 3:
					if i%20 == 3 {
						cache.PurgeExpired()
					} else {
						cache.Get(key)
					}
				}
			}
		}()
	}
	wg.Wait()

	hits, misses := cache.Stats()
	if hits+misses == 0 {
		t.Fatal("expected non-zero cache stats after stress test")
	}
	if cache.Len() > 64 {
		t.Fatalf("cache exceeded capacity 64: len=%d", cache.Len())
	}

	// 取消后台清理协程并等待确认退场
	cancel()
	select {
	case <-stopped:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("janitor goroutine did not stop in time after context cancel")
	}

	// 验证取消后无任何残余 Goroutine 泄漏
	waitForGoroutinesToSettle(t, baseGoroutines, 500*time.Millisecond)
}

func TestSyncPrimitives_OncePoolAtomicErrGroup(t *testing.T) {
	// 1. atomic 计数精准无丢失
	if got := DemoAtomicCounter(50, 1000); got != 50_000 {
		t.Fatalf("expected atomic count 50000, got %d", got)
	}

	// 2. sync.OnceValue 全局严格只初始化 1 次
	execCount, vals := DemoOnceLoader(40)
	if execCount != 1 {
		t.Fatalf("expected initializer to run exactly once, ran %d times", execCount)
	}
	for i, v := range vals {
		if v != "prod-config-v1" {
			t.Fatalf("caller %d got unexpected value %q", i, v)
		}
	}

	// 3. sync.Pool 复用不串脏数据
	poolRes := DemoSyncPool(30)
	for i, s := range poolRes {
		want := fmt.Sprintf("user-%02d", i+1)
		if s != want {
			t.Fatalf("pool data corruption at %d: want %q, got %q", i, want, s)
		}
	}

	// 4. errgroup Fail-Fast：任一任务报错立即取消同伴
	canceledSiblings, err := DemoErrGroupFailFast(context.Background(), 6, 2)
	if !errors.Is(err, ErrDownstreamFailed) {
		t.Fatalf("expected ErrDownstreamFailed, got %v", err)
	}
	if canceledSiblings == 0 {
		t.Fatal("expected sibling tasks to observe context cancellation on fail-fast")
	}
}

func TestContext_TreeCancelCauseWithoutCancelAndNoLeak(t *testing.T) {
	// 1. Context 树形取消与超时取紧验证
	rep := DemoContextTreeCancellation()
	if !rep.Child1CanceledAfterOwnCancel || !rep.ParentStillAlive || !rep.SiblingStillAlive ||
		!rep.SiblingCanceledAfterParent || !rep.TighterDeadlineInherited {
		t.Fatalf("context tree rule check failed: %+v", rep)
	}

	// 2. WithCancelCause 验证自定义取消原因透传
	err, cause := DemoCancelCause()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !errors.Is(cause, ErrClientDisconnected) {
		t.Fatalf("expected cause ErrClientDisconnected, got %v", cause)
	}

	// 3. WithoutCancel 验证上游取消后仍保留 TraceID 完成异步审计
	reqCtx, cancelReq := context.WithCancel(WithTraceID(context.Background(), "tr-audit-001"))
	gotTrace, auditErr := DemoWithoutCancelAudit(reqCtx, cancelReq)
	if auditErr != nil {
		t.Fatalf("expected detached audit to succeed, got err: %v", auditErr)
	}
	if gotTrace != "tr-audit-001" {
		t.Fatalf("expected traceID 'tr-audit-001', got %q", gotTrace)
	}

	// 4. 大规模派生 Goroutine 在 Context 超时/取消后验证 0 泄漏
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	parentCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 使用可中断睡眠，超时后 20 个协程全部瞬间醒来退出
			_ = SleepWithContext(parentCtx, 5*time.Second)
		}()
	}
	wg.Wait()

	if !errors.Is(parentCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", parentCtx.Err())
	}
	waitForGoroutinesToSettle(t, baseGoroutines, 500*time.Millisecond)
}

func waitForGoroutinesToSettle(t *testing.T, baseline int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("potential goroutine leak detected: baseline=%d, current=%d", baseline, runtime.NumGoroutine())
}
