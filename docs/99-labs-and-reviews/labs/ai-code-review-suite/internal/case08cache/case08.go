package case08cache

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// MiniRedis 模拟单线程原子 Redis，支持 SET NX、裸 DEL 与 Lua 校验归属删除。
type MiniRedis struct {
	mu   sync.Mutex
	data map[string]string
}

func NewMiniRedis() *MiniRedis {
	return &MiniRedis{data: make(map[string]string)}
}

func (r *MiniRedis) Get(k string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.data[k]
	return v, ok
}

func (r *MiniRedis) Set(k, v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[k] = v
}

func (r *MiniRedis) Del(k string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.data, k)
}

func (r *MiniRedis) SetNX(k, token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.data[k]; exists {
		return false
	}
	r.data[k] = token
	return true
}

// UnlockIfOwner 模拟 Redis Lua 原子脚本：只有持锁 token 匹配时才允许 DEL。
func (r *MiniRedis) UnlockIfOwner(k, token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.data[k]; ok && cur == token {
		delete(r.data, k)
		return true
	}
	return false
}

// BuggyUnlockWithBareDel 还原 AI 最常犯的分布式锁事故：
// Worker A 业务超时后锁已过期被 Worker B 拿走，A 结束时裸调 redis.Del(key)，把 B 的锁给删了！
func BuggyUnlockWithBareDel(r *MiniRedis, lockKey string) {
	r.Del(lockKey) // ❌ 坑 1：不校验锁归属 token，直接删掉别人刚拿到的锁！
}

// FixedUnlockWithLua 生产级修复：必须使用 Lua 原子脚本校验 token 后删除。
func FixedUnlockWithLua(r *MiniRedis, lockKey, ownerToken string) bool {
	return r.UnlockIfOwner(lockKey, ownerToken)
}

// BuggySingleflight 还原 AI 写的“裸 Singleflight”连坐取消陷阱：
// 第 1 个调用方把自己的 ctx 直接传给共享回源函数，一旦它 2ms 超时撤退，
// 后面搭顺风车的 10 个健康请求全部被连坐报错取消！
type BuggySingleflight struct {
	mu     sync.Mutex
	calls  map[string]*sfCall
	DBHits atomic.Int64
}

type sfCall struct {
	wg  sync.WaitGroup
	val string
	err error
}

func NewBuggySingleflight() *BuggySingleflight {
	return &BuggySingleflight{calls: make(map[string]*sfCall)}
}

func (g *BuggySingleflight) Do(ctx context.Context, key string, fn func(context.Context) (string, error)) (string, error) {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &sfCall{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	// ❌ 坑 2：直接把第 1 个请求脆弱的 ctx 传进共享回源，牵一发而动全身！
	g.DBHits.Add(1)
	c.val, c.err = fn(ctx)
	c.wg.Done()

	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	return c.val, c.err
}

// SafeSingleflight 生产级修复：
// 回源逻辑使用 context.WithoutCancel(ctx) + 独立后端超时，单人取消绝不连坐他人；
// 每个等待方仍可按自己的 ctx.Done() 提前撤退。
type SafeSingleflight struct {
	mu     sync.Mutex
	calls  map[string]*safeCall
	DBHits atomic.Int64
}

type safeCall struct {
	done chan struct{}
	val  string
	err  error
}

func NewSafeSingleflight() *SafeSingleflight {
	return &SafeSingleflight{calls: make(map[string]*safeCall)}
}

func (g *SafeSingleflight) Do(ctx context.Context, key string, backendTimeout time.Duration, fn func(context.Context) (string, error)) (string, error) {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-c.done:
			return c.val, c.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	c := &safeCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	go func() {
		defer close(c.done)
		// ✅ 修复 2：剥离首个调用方的取消信号，赋予独立后端超时，同时保留 trace 元数据
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backendTimeout)
		defer cancel()
		g.DBHits.Add(1)
		c.val, c.err = fn(bgCtx)

		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
	}()

	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type Summary struct {
	BuggyWorkerBLockStillHeld bool
	FixedWorkerBLockStillHeld bool
	BuggyHealthyCallerErr     error
	FixedHealthyCallerVal     string
	FixedDBHits               int64
}

func RunDemo() Summary {
	// 1) 分布式锁误删对比
	r1 := NewMiniRedis()
	// 假设 Worker A 超时，锁已过期，Worker B 刚拿到锁
	r1.Set("lock:sku:1", "token-B")
	BuggyUnlockWithBareDel(r1, "lock:sku:1")
	_, buggyStillHeld := r1.Get("lock:sku:1")

	r2 := NewMiniRedis()
	r2.Set("lock:sku:1", "token-B")
	FixedUnlockWithLua(r2, "lock:sku:1", "token-A") // A 尝试释放，但 token 不匹配被拒绝
	_, fixedStillHeld := r2.Get("lock:sku:1")

	// 2) Singleflight 连坐取消对比
	slowDB := func(ctx context.Context) (string, error) {
		timer := time.NewTimer(15 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return "product-detail-v2", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}

	// Buggy: 请求 1 在 2ms 取消，把请求 2 也一起拖死！
	bsf := NewBuggySingleflight()
	var buggyHealthyErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctx1, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		defer cancel()
		_, _ = bsf.Do(ctx1, "sku:99", slowDB)
	}()
	time.Sleep(1 * time.Millisecond) // 确保请求 1 成为 leader，请求 2 搭便车
	go func() {
		defer wg.Done()
		_, buggyHealthyErr = bsf.Do(context.Background(), "sku:99", slowDB)
	}()
	wg.Wait()

	// Fixed: 请求 1 在 2ms 取消，请求 2 依然顺利拿到正确数据且只打库 1 次！
	ssf := NewSafeSingleflight()
	var fixedHealthyVal string
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctx1, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		defer cancel()
		_, _ = ssf.Do(ctx1, "sku:99", 100*time.Millisecond, slowDB)
	}()
	time.Sleep(1 * time.Millisecond)
	go func() {
		defer wg.Done()
		fixedHealthyVal, _ = ssf.Do(context.Background(), "sku:99", 100*time.Millisecond, slowDB)
	}()
	wg.Wait()

	return Summary{
		BuggyWorkerBLockStillHeld: buggyStillHeld,
		FixedWorkerBLockStillHeld: fixedStillHeld,
		BuggyHealthyCallerErr:     buggyHealthyErr,
		FixedHealthyCallerVal:     fixedHealthyVal,
		FixedDBHits:               ssf.DBHits.Load(),
	}
}
