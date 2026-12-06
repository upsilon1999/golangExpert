package main

import (
	"container/list"
	"sync"
)

type buggyEntry[K comparable, V any] struct {
	key   K
	value V
}

// BuggyLRU 是一个“看起来加了锁，实则埋藏经典 Data Race”的反面教材！
//
// 隐蔽 Bug 根因（也是 AI 和初学者写并发 LRU 最常犯的错）：
//   看到 Get() 叫“读方法”，就想当然地用了 RWMutex.RLock()！
//   但 LRU 的 Get() 并不是纯读操作——它会调用 c.order.MoveToFront(elem) 修改双向链表的前后指针，
//   还会自增 c.hits++！当多个协程同时进入 RLock() 并发改链表指针与计数器时，
//   立刻触发严重的数据竞态（Data Race）甚至破坏链表结构导致死循环或崩溃！
type BuggyLRU[K comparable, V any] struct {
	mu       sync.RWMutex
	capacity int
	items    map[K]*list.Element
	order    *list.List
	hits     int64
}

func NewBuggyLRU[K comparable, V any](capacity int) *BuggyLRU[K, V] {
	if capacity <= 0 {
		capacity = 1
	}
	return &BuggyLRU[K, V]{
		capacity: capacity,
		items:    make(map[K]*list.Element, capacity),
		order:    list.New(),
	}
}

func (c *BuggyLRU[K, V]) Put(key K, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.items[key]; ok {
		elem.Value.(*buggyEntry[K, V]).value = val
		c.order.MoveToFront(elem)
		return
	}
	if c.order.Len() >= c.capacity {
		oldest := c.order.Back()
		if oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*buggyEntry[K, V]).key)
		}
	}
	elem := c.order.PushFront(&buggyEntry[K, V]{key: key, value: val})
	c.items[key] = elem
}

// Get ❌ 故意埋雷：在 RLock() 共享读锁内修改了双向链表指针与 hits 计数器！
func (c *BuggyLRU[K, V]) Get(key K) (V, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var zero V
	elem, ok := c.items[key]
	if !ok {
		return zero, false
	}
	// 💥 Data Race 案发现场：多个读协程同时非原子自增 hits，并改写双向链表前后指针！
	c.hits++
	c.order.MoveToFront(elem)
	return elem.Value.(*buggyEntry[K, V]).value, true
}
