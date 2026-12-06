package seckill

import (
	"runtime"
	"sync"
	"time"
)

// LocalSimulator 用于离线单元测试（无需 Docker Redis 即可 100% 稳定复现核心并发原理）：
// 1. 对比“非原子 GET → 判断 → DECR（TOCTOU 超卖）”与“单线程 Lua 原子执行（零超卖）”；
// 2. 对比“无 Token 校验直接 DEL（误删他人锁）”与“Token+Lua 原子解锁（防误删）”。
type LocalSimulator struct {
	mu     sync.Mutex
	stock  map[string]int
	buyers map[string]map[string]struct{}

	lockMu sync.Mutex
	locks  map[string]lockEntry
}

type lockEntry struct {
	token     string
	expiresAt time.Time
}

func NewLocalSimulator() *LocalSimulator {
	return &LocalSimulator{
		stock:  make(map[string]int),
		buyers: make(map[string]map[string]struct{}),
		locks:  make(map[string]lockEntry),
	}
}

func (s *LocalSimulator) InitStock(skuID string, qty int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stock[skuID] = qty
	s.buyers[skuID] = make(map[string]struct{})
}

func (s *LocalSimulator) Stock(skuID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stock[skuID]
}

// DeductNaive 模拟“GET → 业务判断 → DECR”拆成两步网络往返的非原子写法。
// 每次读和写之间主动释放锁并让出调度（模拟真实网络 RTT 时间窗），必然复现超卖！
func (s *LocalSimulator) DeductNaive(skuID string, qty int) bool {
	s.mu.Lock()
	current := s.stock[skuID]
	s.mu.Unlock()

	if current < qty {
		return false
	}

	// 模拟真实网络 RTT 窗口：此时其他 Goroutine 也正在读取同一个 current 值
	runtime.Gosched()
	time.Sleep(100 * time.Microsecond)

	s.mu.Lock()
	s.stock[skuID] -= qty
	s.mu.Unlock()
	return true
}

// DeductAtomicLua 模拟 Redis 单线程事件循环执行 Lua 脚本的完整原子语义：
// 整个“查重 + 判库存 + 扣减 + 记名”过程在同一个临界区内不可打断。
func (s *LocalSimulator) DeductAtomicLua(skuID, userID string, qty int) SeckillCode {
	if qty <= 0 {
		return CodeInvalidQuantity
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	bSet, ok := s.buyers[skuID]
	if !ok {
		return CodeStockNotFound
	}
	if _, bought := bSet[userID]; bought {
		return CodeDuplicateUser
	}
	if s.stock[skuID] < qty {
		return CodeInsufficient
	}
	s.stock[skuID] -= qty
	bSet[userID] = struct{}{}
	return CodeSuccess
}

// RollbackAtomicLua 模拟 Redis 补偿回补脚本（幂等）。
func (s *LocalSimulator) RollbackAtomicLua(skuID, userID string, qty int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	bSet, ok := s.buyers[skuID]
	if !ok {
		return false
	}
	if _, bought := bSet[userID]; !bought {
		return false
	}
	delete(bSet, userID)
	s.stock[skuID] += qty
	return true
}

// TryLock 模拟 SET key token NX PX ttl。
func (s *LocalSimulator) TryLock(key, token string, ttl time.Duration, now time.Time) bool {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()

	if existing, ok := s.locks[key]; ok && now.Before(existing.expiresAt) {
		return false
	}
	s.locks[key] = lockEntry{token: token, expiresAt: now.Add(ttl)}
	return true
}

// UnlockNaive 反面教材（❌）：不比对 token 直接 DEL，极易误删他人刚抢到的锁！
func (s *LocalSimulator) UnlockNaive(key string) {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	delete(s.locks, key)
}

// UnlockSafeLua 正确做法（✅）：原子比对 token，仅当仍属于自己时才删除。
func (s *LocalSimulator) UnlockSafeLua(key, token string, now time.Time) bool {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()

	existing, ok := s.locks[key]
	if !ok || !now.Before(existing.expiresAt) {
		return false
	}
	if existing.token != token {
		return false
	}
	delete(s.locks, key)
	return true
}

func (s *LocalSimulator) LockHolder(key string, now time.Time) string {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	existing, ok := s.locks[key]
	if !ok || !now.Before(existing.expiresAt) {
		return ""
	}
	return existing.token
}
