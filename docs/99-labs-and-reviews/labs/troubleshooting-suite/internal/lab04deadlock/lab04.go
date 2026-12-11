package lab04deadlock

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// ErrDeadlockDetected 模拟 PostgreSQL SQLSTATE 40P01: deadlock detected。
var ErrDeadlockDetected = errors.New("ERROR: deadlock detected (SQLSTATE 40P01)")

// ErrInsufficientFunds 表示账户余额不足。
var ErrInsufficientFunds = errors.New("insufficient funds")

// RowLockManager 模拟 PostgreSQL 的行级锁与死锁检测器（Wait-For Graph 环路检测）。
type RowLockManager struct {
	mu       sync.Mutex
	cond     *sync.Cond
	owners   map[int64]int64 // rowID -> txID
	waiting  map[int64]int64 // txID -> waitingForRowID
	nextTxID atomic.Int64
}

// NewRowLockManager 创建一个带实时环路死锁检测的行锁管理器。
func NewRowLockManager() *RowLockManager {
	m := &RowLockManager{
		owners:  make(map[int64]int64),
		waiting: make(map[int64]int64),
	}
	m.cond = sync.NewCond(&m.mu)
	return m
}

// Begin 开启一个模拟事务并返回唯一 txID。
func (m *RowLockManager) Begin() int64 {
	return m.nextTxID.Add(1)
}

// LockForUpdate 模拟 `SELECT ... FROM accounts WHERE id = $1 FOR UPDATE`。
// 如果检测到等待图成环（txA 等 txB，txB 等 txA），立即像 PostgreSQL 一样中止当前事务并返回 SQLSTATE 40P01。
func (m *RowLockManager) LockForUpdate(txID, rowID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for {
		owner, locked := m.owners[rowID]
		if !locked || owner == txID {
			m.owners[rowID] = txID
			delete(m.waiting, txID)
			return nil
		}

		// 检查等待图是否形成环路（txID -> rowID -> owner -> ... -> txID）
		if m.wouldDeadlockLocked(txID, owner) {
			delete(m.waiting, txID)
			return fmt.Errorf("%w: tx %d waiting for row %d held by tx %d", ErrDeadlockDetected, txID, rowID, owner)
		}

		m.waiting[txID] = rowID
		m.cond.Wait()
	}
}

func (m *RowLockManager) wouldDeadlockLocked(selfTx, curOwner int64) bool {
	visited := map[int64]bool{selfTx: true}
	curr := curOwner
	for {
		if visited[curr] {
			return true
		}
		visited[curr] = true
		waitRow, isWaiting := m.waiting[curr]
		if !isWaiting {
			return false
		}
		nextOwner, locked := m.owners[waitRow]
		if !locked {
			return false
		}
		curr = nextOwner
	}
}

// ReleaseAll 模拟 COMMIT / ROLLBACK 释放该事务持有的全部行锁。
func (m *RowLockManager) ReleaseAll(txID int64) {
	m.mu.Lock()
	for rowID, owner := range m.owners {
		if owner == txID {
			delete(m.owners, rowID)
		}
	}
	delete(m.waiting, txID)
	m.cond.Broadcast()
	m.mu.Unlock()
}

// LedgerBank 模拟带行锁的账本数据库。
type LedgerBank struct {
	locks    *RowLockManager
	dataMu   sync.Mutex
	balances map[int64]int64
}

// NewLedgerBank 初始化测试账户。
func NewLedgerBank(initial map[int64]int64) *LedgerBank {
	copied := make(map[int64]int64, len(initial))
	for k, v := range initial {
		copied[k] = v
	}
	return &LedgerBank{
		locks:    NewRowLockManager(),
		balances: copied,
	}
}

// TotalBalance 计算全行资金总额（用于验证资金守恒定律）。
func (b *LedgerBank) TotalBalance() int64 {
	b.dataMu.Lock()
	defer b.dataMu.Unlock()
	var sum int64
	for _, v := range b.balances {
		sum += v
	}
	return sum
}

// TransferBuggy ❌ 反模式：按调用者传入的 (fromID, toID) 任意顺序加行锁！
// 当并发出现 A->B 与 B->A 反向转账时，tx1 锁住 A 等 B，tx2 锁住 B 等 A，必然触发 SQLSTATE 40P01 死锁！
func (b *LedgerBank) TransferBuggy(fromID, toID, amount int64, holdWindow time.Duration) error {
	if fromID == toID || amount <= 0 {
		return nil
	}
	txID := b.locks.Begin()
	defer b.locks.ReleaseAll(txID)

	if err := b.locks.LockForUpdate(txID, fromID); err != nil {
		return err
	}
	// 模拟锁住第一行后的业务校验/网络往返窗口，放大并发交错概率
	if holdWindow > 0 {
		time.Sleep(holdWindow)
	}
	if err := b.locks.LockForUpdate(txID, toID); err != nil {
		return err
	}

	b.dataMu.Lock()
	defer b.dataMu.Unlock()
	if b.balances[fromID] < amount {
		return ErrInsufficientFunds
	}
	b.balances[fromID] -= amount
	b.balances[toID] += amount
	return nil
}

// TransferFixed ✅ 生产级修复：严格按全局固定主键顺序（min(from, to) -> max(from, to)）加行锁！
// 数学上彻底打破死锁四大必要条件之一的“环路等待（Circular Wait）”，无论多少并发反向转账，死锁率恒为 0！
func (b *LedgerBank) TransferFixed(fromID, toID, amount int64, holdWindow time.Duration) error {
	if fromID == toID || amount <= 0 {
		return nil
	}
	txID := b.locks.Begin()
	defer b.locks.ReleaseAll(txID)

	firstID, secondID := fromID, toID
	if firstID > secondID {
		firstID, secondID = secondID, firstID
	}

	// ✅ 永远先锁小 ID，再锁大 ID（对应 SQL: WHERE id IN ($1, $2) ORDER BY id ASC FOR UPDATE）
	if err := b.locks.LockForUpdate(txID, firstID); err != nil {
		return err
	}
	if holdWindow > 0 {
		time.Sleep(holdWindow)
	}
	if err := b.locks.LockForUpdate(txID, secondID); err != nil {
		return err
	}

	b.dataMu.Lock()
	defer b.dataMu.Unlock()
	if b.balances[fromID] < amount {
		return ErrInsufficientFunds
	}
	b.balances[fromID] -= amount
	b.balances[toID] += amount
	return nil
}

// Result 记录 Lab 4 双向并发转账的量化对比结果。
type Result struct {
	TotalTransfers int
	Succeeded      int
	Deadlocks      int
	InitialSum     int64
	FinalSum       int64
}

// RunComparison 并发执行双向互转，对比无序加锁 vs 固定主键序加锁的死锁发生率。
func RunComparison(pairs int) (buggy Result, fixed Result) {
	initial := map[int64]int64{1: 100000, 2: 100000}

	run := func(useFixed bool) Result {
		bank := NewLedgerBank(initial)
		initSum := bank.TotalBalance()
		var (
			wg        sync.WaitGroup
			okCnt     atomic.Int64
			deadCnt   atomic.Int64
			startGate = make(chan struct{})
		)

		for i := 0; i < pairs; i++ {
			wg.Add(2)
			// 协程 A: 1 -> 2
			go func() {
				defer wg.Done()
				<-startGate
				var err error
				if useFixed {
					err = bank.TransferFixed(1, 2, 10, 1*time.Millisecond)
				} else {
					err = bank.TransferBuggy(1, 2, 10, 1*time.Millisecond)
				}
				if errors.Is(err, ErrDeadlockDetected) {
					deadCnt.Add(1)
				} else if err == nil {
					okCnt.Add(1)
				}
			}()
			// 协程 B: 2 -> 1
			go func() {
				defer wg.Done()
				<-startGate
				var err error
				if useFixed {
					err = bank.TransferFixed(2, 1, 10, 1*time.Millisecond)
				} else {
					err = bank.TransferBuggy(2, 1, 10, 1*time.Millisecond)
				}
				if errors.Is(err, ErrDeadlockDetected) {
					deadCnt.Add(1)
				} else if err == nil {
					okCnt.Add(1)
				}
			}()
		}

		close(startGate)
		wg.Wait()
		return Result{
			TotalTransfers: pairs * 2,
			Succeeded:      int(okCnt.Load()),
			Deadlocks:      int(deadCnt.Load()),
			InitialSum:     initSum,
			FinalSum:       bank.TotalBalance(),
		}
	}

	return run(false), run(true)
}
