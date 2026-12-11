package case02leak

import (
	"testing"
	"time"
)

func TestCase02GoroutineAndTimerLeak(t *testing.T) {
	sum := RunDemo()
	if sum.BuggyLeakedGoroutines < 15 {
		t.Fatalf("expected buggy timeout wrapper to leak ~20 goroutines, got %d", sum.BuggyLeakedGoroutines)
	}
	if sum.FixedLeakedGoroutines > 2 {
		t.Fatalf("expected fixed timeout wrapper to leak 0 goroutines, got %d", sum.FixedLeakedGoroutines)
	}

	// 验证可复用 Timer 循环可正确消费全部消息并立即退出
	ch := make(chan int, 100)
	for i := range 100 {
		ch <- i
	}
	close(ch)
	if got := FixedLoopWithReusableTimer(ch, time.Minute); got != 100 {
		t.Fatalf("expected 100 messages processed, got %d", got)
	}
}
