package main

import (
	"container/list"
	"context"
	"sync"
	"time"
)

type cacheEntry[K comparable, V any] struct {
	key       K
	value     V
	expiresAt time.Time // 零值表示永不过期
}

func (e *cacheEntry[K, V]) isExpired(now time.Time) bool {
	return !e.expiresAt.IsZero() && now.After(e.expiresAt)
}

// SafeLRU 是生产级并发安全泛型 LRU Cache：
//   1. 使用排他锁 sync.Mutex 统一保护 map、双向链表指针与统计计数（因为 Get 也会修改链表顺序）；
//   2. 支持可选 TTL 过期时间（懒删除 + 后台定期巡检删除）；
//   3. 后台巡检协程 StartJanitor 完全由 context.Context 驱动，取消后立刻退出、零 Goroutine 泄漏。
type SafeLRU[K comparable, V any] struct {
	mu       sync.Mutex
	capacity int
	items    map[K]*list.Element
	order    *list.List
	hits     int64
	misses   int64
}

func NewSafeLRU[K comparable, V any](capacity int) *SafeLRU[K, V] {
	if capacity <= 0 {
		capacity = 1
	}
	return &SafeLRU[K, V]{
		capacity: capacity,
		items:    make(map[K]*list.Element, capacity),
		order:    list.New(),
	}
}

// Put 写入永不过期的缓存条目。
func (c *SafeLRU[K, V]) Put(key K, val V) {
	c.PutWithTTL(key, val, 0)
}

// PutWithTTL 写入带 TTL 过期时间的缓存条目（ttl <= 0 表示永不过期）。
func (c *SafeLRU[K, V]) PutWithTTL(key K, val V, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}

	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*cacheEntry[K, V])
		entry.value = val
		entry.expiresAt = exp
		c.order.MoveToFront(elem)
		return
	}

	if c.order.Len() >= c.capacity {
		c.evictOldestLocked()
	}

	elem := c.order.PushFront(&cacheEntry[K, V]{
		key:       key,
		value:     val,
		expiresAt: exp,
	})
	c.items[key] = elem
}

// Get 读取并刷新热点顺序。
// 注意：必须使用 sync.Mutex 排他锁，绝不能误用 RWMutex.RLock()！
func (c *SafeLRU[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var zero V
	elem, ok := c.items[key]
	if !ok {
		c.misses++
		return zero, false
	}

	entry := elem.Value.(*cacheEntry[K, V])
	if entry.isExpired(time.Now()) {
		// 懒过期删除：命中已过期条目时顺手移除
		c.removeElementLocked(elem)
		c.misses++
		return zero, false
	}

	c.order.MoveToFront(elem)
	c.hits++
	return entry.value, true
}

// Len 返回当前缓存中的条目数量。
func (c *SafeLRU[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Stats 返回并发安全的命中与未命中统计。
func (c *SafeLRU[K, V]) Stats() (hits, misses int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

// PurgeExpired 主动扫描并清理所有已过期条目，返回本次清理的条数。
func (c *SafeLRU[K, V]) PurgeExpired() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	removed := 0
	// 从队尾向队头遍历，注意先保存 Prev() 再删除当前节点，避免断链
	for elem := c.order.Back(); elem != nil; {
		prev := elem.Prev()
		entry := elem.Value.(*cacheEntry[K, V])
		if entry.isExpired(now) {
			c.removeElementLocked(elem)
			removed++
		}
		elem = prev
	}
	return removed
}

// StartJanitor 启动由 ctx 掌控生命周期的后台过期清理协程。
// 当外部调用 cancel() 时，清理协程立刻停止 Ticker 并关闭返回的 stopped 通道（零 Goroutine 泄漏）。
func (c *SafeLRU[K, V]) StartJanitor(ctx context.Context, interval time.Duration) <-chan struct{} {
	stopped := make(chan struct{})
	if interval <= 0 {
		close(stopped)
		return stopped
	}

	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.PurgeExpired()
			}
		}
	}()

	return stopped
}

// 后缀 Locked 提醒维护者：调用本私有方法前必须已经持有 c.mu.Lock()（避免 Go 不可重入死锁）。
func (c *SafeLRU[K, V]) evictOldestLocked() {
	oldest := c.order.Back()
	if oldest != nil {
		c.removeElementLocked(oldest)
	}
}

func (c *SafeLRU[K, V]) removeElementLocked(elem *list.Element) {
	c.order.Remove(elem)
	entry := elem.Value.(*cacheEntry[K, V])
	delete(c.items, entry.key)
}
