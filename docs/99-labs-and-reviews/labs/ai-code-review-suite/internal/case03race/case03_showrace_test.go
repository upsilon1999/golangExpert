//go:build showrace

package case03race

import (
	"sync"
	"testing"
)

// TestBuggyRLockTriggersDataRace 仅在传入 -tags=showrace 时运行，
// 供学员亲眼见证 go test -race 如何当场抓获“RLock 里写共享状态”的 AI 缺陷！
// 运行命令：go test -race -tags=showrace -v ./internal/case03race/...
func TestBuggyRLockTriggersDataRace(t *testing.T) {
	cache := NewBuggyStatsCache(map[string]string{"sku:1": "iphone"})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_, _ = cache.Get("sku:1")
			}
		}()
	}
	wg.Wait()
}
