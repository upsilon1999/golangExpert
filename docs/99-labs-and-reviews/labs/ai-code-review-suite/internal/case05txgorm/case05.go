package case05txgorm

import (
	"errors"
	"sync"
	"time"
)

var (
	ErrInsufficientBalance = errors.New("insufficient balance")
	ErrDownstreamFailed    = errors.New("downstream audit failed")
)

type Account struct {
	ID      int64
	Balance int64
	Active  bool
	Quota   int64
}

// MiniDB 轻量内存事务与类 GORM 更新引擎，用来在零外部数据库下精确复现：
// 1. 先查后改（Check-then-Act）并发超扣；
// 2. GORM Updates(struct) 忽略零值（false / 0）；
// 3. Transaction 闭包里误用外层 db 而非 tx 导致回滚逃逸。
type MiniDB struct {
	mu       sync.Mutex
	accounts map[int64]Account
}

type MiniTx struct {
	db      *MiniDB
	staging map[int64]Account
}

func NewMiniDB(initAccounts ...Account) *MiniDB {
	m := make(map[int64]Account, len(initAccounts))
	for _, a := range initAccounts {
		m[a.ID] = a
	}
	return &MiniDB{accounts: m}
}

func (db *MiniDB) Get(id int64) Account {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.accounts[id]
}

func (db *MiniDB) SetBalance(id, balance int64) {
	db.mu.Lock()
	defer db.mu.Unlock()
	a := db.accounts[id]
	a.Balance = balance
	db.accounts[id] = a
}

// AtomicDebit 对应 PostgreSQL 的原子条件更新：
// UPDATE accounts SET balance = balance - $1 WHERE id = $2 AND balance >= $1
func (db *MiniDB) AtomicDebit(id, amount int64) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	a := db.accounts[id]
	if a.Balance < amount {
		return ErrInsufficientBalance
	}
	a.Balance -= amount
	db.accounts[id] = a
	return nil
}

// UpdatesStruct 模拟 GORM 默认 Updates(struct) 行为：只更新非零字段，静默忽略 false / 0 / ""！
func (db *MiniDB) UpdatesStruct(id int64, patch Account) {
	db.mu.Lock()
	defer db.mu.Unlock()
	a := db.accounts[id]
	if patch.Balance != 0 {
		a.Balance = patch.Balance
	}
	if patch.Active { // 零值 false 被静默跳过！
		a.Active = patch.Active
	}
	if patch.Quota != 0 { // 零值 0 被静默跳过！
		a.Quota = patch.Quota
	}
	db.accounts[id] = a
}

// UpdatesMap 模拟 GORM Select(...).Updates(...) 或 Updates(map[string]any)，允许显式写入零值。
func (db *MiniDB) UpdatesMap(id int64, fields map[string]any) {
	db.mu.Lock()
	defer db.mu.Unlock()
	a := db.accounts[id]
	if v, ok := fields["active"].(bool); ok {
		a.Active = v
	}
	if v, ok := fields["quota"].(int64); ok {
		a.Quota = v
	}
	db.accounts[id] = a
}

// Transaction 模拟 gorm.DB.Transaction：只有通过 tx 执行的写入才会在返回 error 时回滚！
func (db *MiniDB) Transaction(fn func(tx *MiniTx) error) error {
	db.mu.Lock()
	staging := make(map[int64]Account, len(db.accounts))
	for k, v := range db.accounts {
		staging[k] = v
	}
	db.mu.Unlock()

	tx := &MiniTx{db: db, staging: staging}
	if err := fn(tx); err != nil {
		// 回滚：直接丢弃 tx.staging；但若调用方误用了外层 db，则外层 db 的修改已经永久逃逸！
		return err
	}

	db.mu.Lock()
	db.accounts = tx.staging
	db.mu.Unlock()
	return nil
}

func (tx *MiniTx) Debit(id, amount int64) error {
	a := tx.staging[id]
	if a.Balance < amount {
		return ErrInsufficientBalance
	}
	a.Balance -= amount
	tx.staging[id] = a
	return nil
}

// BuggyConcurrentDebit 还原 AI 写的“先查后改”非原子扣款：并发请求读到同一个余额并各自扣成负数或超卖！
func BuggyConcurrentDebit(db *MiniDB, id, amount int64) error {
	acc := db.Get(id)
	if acc.Balance < amount {
		return ErrInsufficientBalance
	}
	// 模拟真实业务中两次 SQL 之间的网络往返窗口
	time.Sleep(2 * time.Millisecond)
	db.SetBalance(id, acc.Balance-amount)
	return nil
}

// BuggyDisableAccountWithGORM 还原 AI 写的 GORM 零值更新失效 + 事务闭包误用外层 db。
func BuggyDisableAccountWithGORM(db *MiniDB, id int64) error {
	// ❌ 坑 2：Updates(struct) 静默跳过 Active: false 和 Quota: 0，冻结账号完全未生效！
	db.UpdatesStruct(id, Account{Active: false, Quota: 0})

	return db.Transaction(func(tx *MiniTx) error {
		// ❌ 坑 3：事务回调里误用了外层 db.AtomicDebit，而非参数 tx.Debit！
		if err := db.AtomicDebit(id, 30); err != nil {
			return err
		}
		// 后续步骤失败触发回滚，但外层 db 的扣款已经永久逃逸！
		return ErrDownstreamFailed
	})
}

// FixedDisableAccountWithGORM 生产级修复：显式 map/Select 更新零值 + 事务内全程使用 tx。
func FixedDisableAccountWithGORM(db *MiniDB, id int64) error {
	db.UpdatesMap(id, map[string]any{
		"active": false,
		"quota":  int64(0),
	})

	return db.Transaction(func(tx *MiniTx) error {
		if err := tx.Debit(id, 30); err != nil {
			return err
		}
		return ErrDownstreamFailed
	})
}

type Summary struct {
	BuggyOversellSuccessCount int
	FixedAtomicSuccessCount   int
	BuggyAccountActiveAfter   bool
	BuggyAccountQuotaAfter    int64
	BuggyBalanceAfterRollback int64
	FixedAccountActiveAfter   bool
	FixedAccountQuotaAfter    int64
	FixedBalanceAfterRollback int64
}

func RunDemo() Summary {
	// 1) 并发超卖对比：初始余额 100，每次扣 60，5 个并发请求理论上最多成功 1 次
	db1 := NewMiniDB(Account{ID: 1, Balance: 100, Active: true, Quota: 500})
	var wg sync.WaitGroup
	var mu1 sync.Mutex
	buggyOK := 0
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := BuggyConcurrentDebit(db1, 1, 60); err == nil {
				mu1.Lock()
				buggyOK++
				mu1.Unlock()
			}
		}()
	}
	wg.Wait()

	db2 := NewMiniDB(Account{ID: 1, Balance: 100, Active: true, Quota: 500})
	var mu2 sync.Mutex
	fixedOK := 0
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := db2.AtomicDebit(1, 60); err == nil {
				mu2.Lock()
				fixedOK++
				mu2.Unlock()
			}
		}()
	}
	wg.Wait()

	// 2) GORM 零值更新丢失 + 事务逃逸对比
	db3 := NewMiniDB(Account{ID: 2, Balance: 100, Active: true, Quota: 500})
	_ = BuggyDisableAccountWithGORM(db3, 2)
	acc3 := db3.Get(2)

	db4 := NewMiniDB(Account{ID: 2, Balance: 100, Active: true, Quota: 500})
	_ = FixedDisableAccountWithGORM(db4, 2)
	acc4 := db4.Get(2)

	return Summary{
		BuggyOversellSuccessCount: buggyOK,
		FixedAtomicSuccessCount:   fixedOK,
		BuggyAccountActiveAfter:   acc3.Active,
		BuggyAccountQuotaAfter:    acc3.Quota,
		BuggyBalanceAfterRollback: acc3.Balance,
		FixedAccountActiveAfter:   acc4.Active,
		FixedAccountQuotaAfter:    acc4.Quota,
		FixedBalanceAfterRollback: acc4.Balance,
	}
}
