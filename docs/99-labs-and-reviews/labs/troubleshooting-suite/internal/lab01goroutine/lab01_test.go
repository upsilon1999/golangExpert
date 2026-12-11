package lab01goroutine

import (
	"testing"
	"time"
)

func TestGoroutineLeakReproAndFix(t *testing.T) {
	buggy, fixed := RunComparison(40, 2*time.Millisecond, 15*time.Millisecond)

	if buggy.TimeoutErrors != 40 {
		t.Fatalf("expected 40 buggy timeouts, got %d", buggy.TimeoutErrors)
	}
	if buggy.LeakedDelta < 30 {
		t.Fatalf("expected buggy implementation to leak >= 30 goroutines, got delta=%d (before=%d, after=%d)",
			buggy.LeakedDelta, buggy.BeforeGoroutines, buggy.AfterGoroutines)
	}

	if fixed.TimeoutErrors != 40 {
		t.Fatalf("expected 40 fixed timeouts, got %d", fixed.TimeoutErrors)
	}
	// 允许运行时后台 GC/sysmon 存在极小波动（<= 2），核心验证 40 个子协程全部回收
	if fixed.LeakedDelta > 2 {
		t.Fatalf("expected fixed implementation to leak ~0 goroutines, got delta=%d (before=%d, after=%d)",
			fixed.LeakedDelta, fixed.BeforeGoroutines, fixed.AfterGoroutines)
	}

	t.Logf("Buggy: before=%d after=%d leaked=+%d | Fixed: before=%d after=%d leaked=+%d",
		buggy.BeforeGoroutines, buggy.AfterGoroutines, buggy.LeakedDelta,
		fixed.BeforeGoroutines, fixed.AfterGoroutines, fixed.LeakedDelta)
}
