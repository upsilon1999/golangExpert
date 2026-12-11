package lab05avalanche

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

// Product 模拟缓存中的热点商品数据。
type Product struct {
	ID         string
	Name       string
	PriceCents int64
}

type cacheEntry struct {
	val       Product
	expiresAt time.Time
}

// MiniCache 模拟带 TTL 的 Redis 缓存（支持自定义时钟以便零等待确定性复现雪崩）。
type MiniCache struct {
	mu    sync.RWMutex
	items map[string]cacheEntry
	nowFn func() time.Time
}

// NewMiniCache 创建模拟缓存。
func NewMiniCache(nowFn func() time.Time) *MiniCache {
	return &MiniCache{
		items: make(map[string]cacheEntry),
		nowFn: nowFn,
	}
}

func (c *MiniCache) Get(key string) (Product, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.items[key]
	if !ok || !c.nowFn().Before(e.expiresAt) {
		return Product{}, false
	}
	return e.val, true
}

func (c *MiniCache) Set(key string, val Product, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items[key] = cacheEntry{
		val:       val,
		expiresAt: c.nowFn().Add(ttl),
	}
}

// SafeSingleflight 是零外部依赖实现的生产级防击穿合并器：
// 1. 同一 Key 并发回源只放行 1 个真实 DB 查询；
// 2. 回调内使用 context.WithoutCancel(ctx) + 独立超时，防止首个请求断连连坐其余 199 个等待者；
// 3. 返回值拷贝（Product struct）防止多协程共享指针导致 Data Race。
type SafeSingleflight struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

type flightCall struct {
	done chan struct{}
	val  Product
	err  error
}

// NewSafeSingleflight 创建安全单飞器。
func NewSafeSingleflight() *SafeSingleflight {
	return &SafeSingleflight{calls: make(map[string]*flightCall)}
}

// Do 执行单飞合并，单个调用方自身超时可及时退出，而不破坏正在进行的公共回源。
func (g *SafeSingleflight) Do(ctx context.Context, key string, backendTimeout time.Duration, fn func(context.Context) (Product, error)) (Product, error) {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-c.done:
			return c.val, c.err // ✅ 值拷贝返回，无指针共享竞态
		case <-ctx.Done():
			return Product{}, ctx.Err()
		}
	}

	c := &flightCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	// ✅ 脱离首个请求取消信号，赋予独立有界回源超时
	go func() {
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backendTimeout)
		defer cancel()

		val, err := fn(bgCtx)
		c.val = val
		c.err = err
		close(c.done)

		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
	}()

	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		return Product{}, ctx.Err()
	}
}

// StampedeResult 记录 Lab 5 缓存击穿与雪崩复现/修复结果。
type StampedeResult struct {
	Concurrency     int
	DBHits          int64
	Succeeded       int64
	CallerCancelled int64
}

// AvalancheResult 记录大批 Key 同步过期的雪崩对比结果。
type AvalancheResult struct {
	TotalKeys       int
	ExpiredAtBaseT  int
	DistinctBuckets int
}

// RunHotKeyStampedeComparison 对比 200 并发同时击穿同一热点 Key 时：
// - Buggy：裸 Cache-Aside，200 个请求全部穿透打爆数据库；
// - Fixed：SafeSingleflight（即便第 1 个请求 1ms 后主动取消，也仅打 DB 1 次，其余 199 人全部成功拿值！）。
func RunHotKeyStampedeComparison(concurrency int) (buggy StampedeResult, fixed StampedeResult) {
	now := time.Now()
	nowFn := func() time.Time { return now }

	// 1. Buggy 版本：无 singleflight，200 并发同时 Miss 全部砸向 DB
	var buggyDBHits, buggyOK atomic.Int64
	buggyCache := NewMiniCache(nowFn)
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			if _, ok := buggyCache.Get("hot:sku:1001"); !ok {
				buggyDBHits.Add(1)
				time.Sleep(15 * time.Millisecond) // 模拟 DB 回源耗时
				p := Product{ID: "1001", Name: "FlashPhone", PriceCents: 399900}
				buggyCache.Set("hot:sku:1001", p, 60*time.Second)
				buggyOK.Add(1)
			}
		}()
	}
	close(gate)
	wg.Wait()
	buggy = StampedeResult{
		Concurrency: concurrency,
		DBHits:      buggyDBHits.Load(),
		Succeeded:   buggyOK.Load(),
	}

	// 2. Fixed 版本：SafeSingleflight + 首请求中途取消不连坐
	var fixedDBHits, fixedOK, fixedCancel atomic.Int64
	fixedCache := NewMiniCache(nowFn)
	sf := NewSafeSingleflight()
	gate2 := make(chan struct{})

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			<-gate2

			ctx := context.Background()
			var cancel context.CancelFunc
			if idx == 0 {
				// 故意让第 1 个打进来的请求在 2ms 后断连取消，验证不会连坐其他 199 个请求！
				ctx, cancel = context.WithTimeout(ctx, 2*time.Millisecond)
				defer cancel()
			}

			if _, ok := fixedCache.Get("hot:sku:1001"); ok {
				fixedOK.Add(1)
				return
			}
			_, err := sf.Do(ctx, "hot:sku:1001", 200*time.Millisecond, func(_ context.Context) (Product, error) {
				fixedDBHits.Add(1)
				time.Sleep(15 * time.Millisecond)
				p := Product{ID: "1001", Name: "FlashPhone", PriceCents: 399900}
				// 加 TTL 随机抖动防止未来同时雪崩
				fixedCache.Set("hot:sku:1001", p, AddTTLJitter(60*time.Second, 15*time.Second))
				return p, nil
			})
			if err != nil {
				fixedCancel.Add(1)
				return
			}
			fixedOK.Add(1)
		}()
	}
	close(gate2)
	wg.Wait()
	fixed = StampedeResult{
		Concurrency:     concurrency,
		DBHits:          fixedDBHits.Load(),
		Succeeded:       fixedOK.Load(),
		CallerCancelled: fixedCancel.Load(),
	}

	return buggy, fixed
}

// AddTTLJitter 返回 base + [0, maxJitter) 的随机抖动 TTL，打散整点集体过期雪崩。
func AddTTLJitter(base, maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return base
	}
	return base + time.Duration(rand.Int64N(int64(maxJitter)))
}

// RunTTLAvalancheComparison 对比 500 个预热 Key 在固定 TTL 下整点 100% 集体失效 vs 加随机抖动平滑分散过期。
func RunTTLAvalancheComparison(totalKeys int, baseTTL, jitter time.Duration) (buggy AvalancheResult, fixed AvalancheResult) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	calc := func(withJitter bool) AvalancheResult {
		buckets := make(map[int]int)
		expiredAtBase := 0
		for i := 0; i < totalKeys; i++ {
			ttl := baseTTL
			if withJitter {
				ttl = AddTTLJitter(baseTTL, jitter)
			}
			exp := t0.Add(ttl)
			sec := int(exp.Sub(t0) / time.Second)
			buckets[sec]++
			if !exp.After(t0.Add(baseTTL)) {
				expiredAtBase++
			}
		}
		return AvalancheResult{
			TotalKeys:       totalKeys,
			ExpiredAtBaseT:  expiredAtBase,
			DistinctBuckets: len(buckets),
		}
	}

	return calc(false), calc(true)
}
