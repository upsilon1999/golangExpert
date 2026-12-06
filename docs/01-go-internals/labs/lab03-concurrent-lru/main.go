package main

import (
	"context"
	"fmt"
	"time"
)

func main() {
	fmt.Println("================================================================")
	fmt.Println(" Mini-Lab 3：共享内存竞态、sync 原语全家桶、并发 LRU 与 Context")
	fmt.Println("================================================================")

	runSyncDemos()
	runSafeLRUDemo()
	runContextDemos()

	fmt.Println("\n全部安全版演示运行完毕！")
	fmt.Println("提示：想亲眼看到 -race 抓出并发 LRU 的 RLock 数据竞态？请执行：")
	fmt.Println(`  $env:RUN_BUGGY_RACE="1"; go test -v -race -run TestBuggyLRU_ReproduceDataRace ./...`)
}

func runSyncDemos() {
	fmt.Println("\n=== Demo 1: 裸 count++ 丢数据现象 vs sync 原语全家桶（atomic / OnceValue / Pool / errgroup） ===")

	const goroutines, perG = 100, 1000
	expected := int64(goroutines * perG)
	unsafeTotal := DemoUnsafeCounter(goroutines, perG)
	safeTotal := DemoAtomicCounter(goroutines, perG)
	fmt.Printf("100 协程各累加 1000 次（理论值=%d）-> 裸 count++ 实际=%d（丢失 %d 次！） | atomic.Int64 实际=%d（100%% 精准）\n",
		expected, unsafeTotal, expected-unsafeTotal, safeTotal)

	execCount, vals := DemoOnceLoader(50)
	fmt.Printf("sync.OnceValue 50 协程并发初始化 -> 底层加载函数实际仅执行: %d 次，结果=%q\n", execCount, vals[0])

	poolOut := DemoSyncPool(5)
	fmt.Printf("sync.Pool 复用 Buffer（带 Reset 防串数据）输出: %v\n", poolOut)

	canceledCount, err := DemoErrGroupFailFast(context.Background(), 6, 2)
	fmt.Printf("errgroup Fail-Fast -> 捕获首个错误: %v | 及时联动取消同伴数: %d\n", err, canceledCount)
}

func runSafeLRUDemo() {
	fmt.Println("\n=== Demo 2: 并发安全泛型 SafeLRU（淘汰顺序 + TTL + Context 后台清理） ===")

	cache := NewSafeLRU[string, string](2)
	cache.Put("k1", "v1")
	cache.Put("k2", "v2")
	// 访问 k1 会将其刷新到链表头部，使 k2 变成最冷数据
	if v, ok := cache.Get("k1"); ok {
		fmt.Printf("命中 k1=%s（已刷新为最新热点，此时 k2 变为最久未用）\n", v)
	}
	// 容量为 2，写入 k3 会淘汰最冷的 k2
	cache.Put("k3", "v3")
	_, k2Exists := cache.Get("k2")
	_, k1Exists := cache.Get("k1")
	fmt.Printf("写入 k3 后 -> k1 存在=%v, k2 被淘汰=%v\n", k1Exists, !k2Exists)

	// 演示 TTL 过期 + Context 驱动的后台清理器优雅退出
	ttlCache := NewSafeLRU[string, string](10)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := ttlCache.StartJanitor(ctx, 15*time.Millisecond)

	ttlCache.PutWithTTL("session-1", "alice", 30*time.Millisecond)
	fmt.Printf("刚写入带 30ms TTL 的 session-1 -> 当前长度: %d\n", ttlCache.Len())
	time.Sleep(60 * time.Millisecond)
	fmt.Printf("60ms 后后台清理协程已自动清除过期键 -> 当前长度: %d\n", ttlCache.Len())

	// 取消 Context 并等待后台协程彻底退场（防 Goroutine 泄漏）
	cancel()
	<-stopped
	fmt.Println("已通过 Context 取消信号优雅停止后台清理协程（零泄漏）")
}

func runContextDemos() {
	fmt.Println("\n=== Demo 3: context.Context 树形取消、Cause 与 WithoutCancel ===")

	report := DemoContextTreeCancellation()
	fmt.Printf("Context 树规则验证 -> 子取消隔离(父存活=%v, 兄弟存活=%v) | 父取消级联兄弟=%v | 超时取紧=%v\n",
		report.ParentStillAlive, report.SiblingStillAlive,
		report.SiblingCanceledAfterParent, report.TighterDeadlineInherited)

	err, cause := DemoCancelCause()
	fmt.Printf("WithCancelCause -> ctx.Err()=%v | context.Cause(ctx)=%v\n", err, cause)

	reqCtx, cancelReq := context.WithCancel(WithTraceID(context.Background(), "trace-2026-xyz"))
	auditTraceID, auditErr := DemoWithoutCancelAudit(reqCtx, cancelReq)
	fmt.Printf("WithoutCancel 脱钩异步审计 -> 上游已取消，审计仍成功拿到 TraceID=%q, err=%v\n",
		auditTraceID, auditErr)
}
