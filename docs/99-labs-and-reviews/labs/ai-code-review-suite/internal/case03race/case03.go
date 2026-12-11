package case03race

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// BuggyStatsCache 还原 AI 极爱写出的隐蔽竞态代码：
// 看到方法名是 Get 就惯性用了 RLock()，却在读锁保护的临界区里修改了 hits++ 和 lastAccess！
type BuggyStatsCache struct {
	mu      sync.RWMutex
	data    map[string]string
	hits    int64
	lastKey string
}

func NewBuggyStatsCache(initial map[string]string) *BuggyStatsCache {
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &BuggyStatsCache{
		data: cp,
	}
}

func (c *BuggyStatsCache) Get(key string) (string, bool) {
	c.mu.RLock() // ❌ 坑 1：RLock 允许多个协程同时进入，但下面两行都在写共享内存！
	defer c.mu.RUnlock()

	v, ok := c.data[key]
	if ok {
		c.hits++        // ❌ Data Race：多协程并发读写 int64
		c.lastKey = key // ❌ Data Race：多协程并发写 string 头（可引发内存撕裂）
	}
	return v, ok
}

// FixedStatsCache 生产级修复：
// 只要临界区写 map/结构体字段，就必须使用排他写锁 Lock()；
// 纯统计计数则可用 atomic.Int64 降低锁竞争。
type FixedStatsCache struct {
	mu         sync.Mutex
	data       map[string]string
	lastAccess map[string]time.Time
	hits       atomic.Int64
}

func NewFixedStatsCache(initial map[string]string) *FixedStatsCache {
	cp := make(map[string]string, len(initial))
	for k, v := range initial {
		cp[k] = v
	}
	return &FixedStatsCache{
		data:       cp,
		lastAccess: make(map[string]time.Time, len(initial)),
	}
}

func (c *FixedStatsCache) Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	v, ok := c.data[key]
	if ok {
		c.hits.Add(1)
		c.lastAccess[key] = time.Now()
	}
	return v, ok
}

func (c *FixedStatsCache) Hits() int64 {
	return c.hits.Load()
}

// BuggyUnboundedFanOut 还原 AI 的另一个高频并发坑：任务数组有多大就开多少个 goroutine，毫无背压！
func BuggyUnboundedFanOut(tasks []int, work func(int)) int32 {
	var inFlight, peak atomic.Int32
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Add(1)
		go func(id int) { // ❌ 坑 2：无上限 go func()，5 万个任务瞬间打爆下游连接池与内存
			defer wg.Done()
			cur := inFlight.Add(1)
			updatePeak(&peak, cur)
			work(id)
			inFlight.Add(-1)
		}(t)
	}
	wg.Wait()
	return peak.Load()
}

// FixedBoundedFanOut 生产级修复：用有界信号量（或 errgroup.SetLimit）把最大并发度锁死在 limit 以内。
func FixedBoundedFanOut(ctx context.Context, tasks []int, limit int, work func(int)) int32 {
	if limit <= 0 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	var inFlight, peak atomic.Int32
	var wg sync.WaitGroup

	for _, t := range tasks {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return peak.Load()
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			defer func() { <-sem }()
			cur := inFlight.Add(1)
			updatePeak(&peak, cur)
			work(id)
			inFlight.Add(-1)
		}(t)
	}
	wg.Wait()
	return peak.Load()
}

func updatePeak(peak *atomic.Int32, cur int32) {
	for {
		old := peak.Load()
		if cur <= old || peak.CompareAndSwap(old, cur) {
			return
		}
	}
}

type Summary struct {
	FixedHits         int64
	BuggyPeakInFlight int32
	FixedPeakInFlight int32
}

// RunDemo 展示无界并发峰值爆炸 vs 有界并发池限流，以及 FixedCache 并发零竞态命中。
func RunDemo() Summary {
	cache := NewFixedStatsCache(map[string]string{"sku:1": "iphone"})
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = cache.Get("sku:1")
			}
		}()
	}
	wg.Wait()

	tasks := make([]int, 60)
	slowWork := func(int) { time.Sleep(4 * time.Millisecond) }

	buggyPeak := BuggyUnboundedFanOut(tasks, slowWork)
	fixedPeak := FixedBoundedFanOut(context.Background(), tasks, 8, slowWork)

	return Summary{
		FixedHits:         cache.Hits(),
		BuggyPeakInFlight: buggyPeak,
		FixedPeakInFlight: fixedPeak,
	}
}
