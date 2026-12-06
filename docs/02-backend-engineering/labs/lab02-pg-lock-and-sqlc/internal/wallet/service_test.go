package wallet_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"example.com/lab02-pg-lock-and-sqlc/internal/db"
	"example.com/lab02-pg-lock-and-sqlc/internal/db/sqlc"
	"example.com/lab02-pg-lock-and-sqlc/internal/wallet"
)

// =============================================================================
// 第一部分：零数据库依赖的纯单元测试（基于 sqlc.Querier 接口 Mock）
// 验证 Clean Architecture 价值：即使没启动 Docker，也能毫秒级验证全部业务规则与错误翻译。
// =============================================================================

type fakeStore struct {
	mu          sync.Mutex
	accounts    map[int64]sqlc.Account
	ledgers     []sqlc.LedgerEntry
	lockedOrder []int64
	// 用于模拟乐观锁前 N 次冲突
	optimisticConflictsLeft int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		accounts: map[int64]sqlc.Account{
			1: {ID: 1, Owner: "alice", BalanceCents: 10000, Version: 1},
			2: {ID: 2, Owner: "bob", BalanceCents: 10000, Version: 1},
		},
	}
}

func (f *fakeStore) Queries() sqlc.Querier { return f }

func (f *fakeStore) WithTx(_ context.Context, fn func(q sqlc.Querier) error) error {
	return fn(f)
}

func (f *fakeStore) WithTxOptions(_ context.Context, _ pgx.TxOptions, fn func(q sqlc.Querier) error) error {
	return fn(f)
}

func (f *fakeStore) CreateAccount(_ context.Context, arg sqlc.CreateAccountParams) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := int64(len(f.accounts) + 1)
	acc := sqlc.Account{ID: id, Owner: arg.Owner, BalanceCents: arg.BalanceCents, Version: 1}
	f.accounts[id] = acc
	return acc, nil
}

func (f *fakeStore) GetAccount(_ context.Context, id int64) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, ok := f.accounts[id]
	if !ok {
		return sqlc.Account{}, pgx.ErrNoRows
	}
	return acc, nil
}

func (f *fakeStore) GetAccountByOwner(_ context.Context, owner string) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, acc := range f.accounts {
		if acc.Owner == owner {
			return acc, nil
		}
	}
	return sqlc.Account{}, pgx.ErrNoRows
}

func (f *fakeStore) GetAccountForUpdate(_ context.Context, id int64) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockedOrder = append(f.lockedOrder, id)
	acc, ok := f.accounts[id]
	if !ok {
		return sqlc.Account{}, pgx.ErrNoRows
	}
	return acc, nil
}

func (f *fakeStore) AddAccountBalance(_ context.Context, arg sqlc.AddAccountBalanceParams) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, ok := f.accounts[arg.ID]
	if !ok {
		return sqlc.Account{}, pgx.ErrNoRows
	}
	acc.BalanceCents += arg.BalanceCents
	acc.Version++
	f.accounts[arg.ID] = acc
	return acc, nil
}

func (f *fakeStore) DeductAccountBalanceAtomic(_ context.Context, arg sqlc.DeductAccountBalanceAtomicParams) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, ok := f.accounts[arg.ID]
	if !ok || acc.BalanceCents < arg.BalanceCents {
		return sqlc.Account{}, pgx.ErrNoRows
	}
	acc.BalanceCents -= arg.BalanceCents
	acc.Version++
	f.accounts[arg.ID] = acc
	return acc, nil
}

func (f *fakeStore) UpdateAccountBalanceOptimistic(_ context.Context, arg sqlc.UpdateAccountBalanceOptimisticParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.optimisticConflictsLeft > 0 {
		f.optimisticConflictsLeft--
		return 0, nil
	}
	acc, ok := f.accounts[arg.ID]
	if !ok || acc.Version != arg.Version || acc.BalanceCents < arg.BalanceCents {
		return 0, nil
	}
	acc.BalanceCents -= arg.BalanceCents
	acc.Version++
	f.accounts[arg.ID] = acc
	return 1, nil
}

func (f *fakeStore) UpdateAccountBalanceUnsafe(_ context.Context, arg sqlc.UpdateAccountBalanceUnsafeParams) (sqlc.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, ok := f.accounts[arg.ID]
	if !ok {
		return sqlc.Account{}, pgx.ErrNoRows
	}
	acc.BalanceCents = arg.BalanceCents
	f.accounts[arg.ID] = acc
	return acc, nil
}

func (f *fakeStore) InsertLedgerEntry(_ context.Context, arg sqlc.InsertLedgerEntryParams) (sqlc.LedgerEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := sqlc.LedgerEntry{
		ID:         int64(len(f.ledgers) + 1),
		AccountID:  arg.AccountID,
		DeltaCents: arg.DeltaCents,
		Reason:     arg.Reason,
	}
	f.ledgers = append(f.ledgers, entry)
	return entry, nil
}

func (f *fakeStore) SumLedgerByAccount(_ context.Context, accountID int64) (sqlc.SumLedgerByAccountRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var row sqlc.SumLedgerByAccountRow
	for _, e := range f.ledgers {
		if e.AccountID == accountID {
			row.EntryCount++
			row.TotalDeltaCents += e.DeltaCents
		}
	}
	return row, nil
}

func (f *fakeStore) ResetLabTables(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = map[int64]sqlc.Account{}
	f.ledgers = nil
	return nil
}

func TestUnit_TranslatePGError(t *testing.T) {
	tests := []struct {
		name    string
		in      error
		wantErr error
	}{
		{
			name:    "pgx.ErrNoRows maps to ErrAccountNotFound",
			in:      pgx.ErrNoRows,
			wantErr: wallet.ErrAccountNotFound,
		},
		{
			name:    "SQLSTATE 23505 maps to ErrDuplicateOwner",
			in:      &pgconn.PgError{Code: "23505", ConstraintName: "accounts_owner_key"},
			wantErr: wallet.ErrDuplicateOwner,
		},
		{
			name:    "SQLSTATE 23514 maps to ErrInsufficientBalance",
			in:      &pgconn.PgError{Code: "23514", ConstraintName: "accounts_balance_cents_check"},
			wantErr: wallet.ErrInsufficientBalance,
		},
		{
			name:    "SQLSTATE 40P01 maps to ErrDeadlockDetected",
			in:      &pgconn.PgError{Code: "40P01", Detail: "Process 1 waits for ShareLock"},
			wantErr: wallet.ErrDeadlockDetected,
		},
		{
			name:    "SQLSTATE 40001 maps to ErrSerializationFail",
			in:      &pgconn.PgError{Code: "40001"},
			wantErr: wallet.ErrSerializationFail,
		},
		{
			name:    "SQLSTATE 55P03 maps to ErrLockTimeout",
			in:      &pgconn.PgError{Code: "55P03"},
			wantErr: wallet.ErrLockTimeout,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := wallet.TranslatePGError(tc.in)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("TranslatePGError(%v) = %v, want errors.Is(_, %v)", tc.in, got, tc.wantErr)
			}
		})
	}
}

func TestUnit_TransferOrderedLocksAscendingID(t *testing.T) {
	fs := newFakeStore()
	svc := wallet.NewService(fs)

	// 故意从大 ID (2) 转给小 ID (1)，验证内部必须先锁 id=1 再锁 id=2
	if err := svc.TransferOrdered(context.Background(), 2, 1, 2500); err != nil {
		t.Fatalf("TransferOrdered failed: %v", err)
	}

	if len(fs.lockedOrder) != 2 || fs.lockedOrder[0] != 1 || fs.lockedOrder[1] != 2 {
		t.Fatalf("expected ascending lock order [1 2], got %v", fs.lockedOrder)
	}
	if fs.accounts[1].BalanceCents != 12500 || fs.accounts[2].BalanceCents != 7500 {
		t.Fatalf("unexpected balances: acc1=%d, acc2=%d", fs.accounts[1].BalanceCents, fs.accounts[2].BalanceCents)
	}
}

func TestUnit_DeductOptimisticRetriesOnConflict(t *testing.T) {
	fs := newFakeStore()
	fs.optimisticConflictsLeft = 2
	svc := wallet.NewService(fs)

	attempts, err := svc.DeductOptimistic(context.Background(), 1, 1000, "unit-test", 5)
	if err != nil {
		t.Fatalf("DeductOptimistic failed: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts (2 conflicts + 1 success), got %d", attempts)
	}
	if fs.accounts[1].BalanceCents != 9000 {
		t.Fatalf("expected balance 9000, got %d", fs.accounts[1].BalanceCents)
	}
}

func TestUnit_DeductAtomicDistinguishesNotFoundVsInsufficient(t *testing.T) {
	fs := newFakeStore()
	svc := wallet.NewService(fs)

	// 余额不足（账户 1 存在但只有 10000 分）
	if err := svc.DeductAtomic(context.Background(), 1, 50000, "too-much"); !errors.Is(err, wallet.ErrInsufficientBalance) {
		t.Fatalf("want ErrInsufficientBalance, got %v", err)
	}

	// 账户不存在
	if err := svc.DeductAtomic(context.Background(), 999, 100, "missing"); !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("want ErrAccountNotFound, got %v", err)
	}
}

// =============================================================================
// 第二部分：连接本机 Docker PostgreSQL 16 的真实并发/MVCC/死锁集成测试
// 启动基础设施：cd infra; docker compose --profile core up -d
// =============================================================================

func setupIntegrationStore(t *testing.T) (*db.PGStore, *wallet.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := db.DefaultPoolConfig(db.ResolveDatabaseURL())
	cfg.MaxConns = 40
	pool, err := db.NewPool(ctx, cfg)
	if err != nil {
		t.Skipf("跳过 PostgreSQL 集成测试（无法连接本地数据库 %s）：%v\n提示：请在 infra/ 目录执行 docker compose --profile core up -d", cfg.DatabaseURL, err)
	}
	t.Cleanup(pool.Close)

	if err := db.ApplyEmbeddedMigration(ctx, pool); err != nil {
		t.Fatalf("apply migration failed: %v", err)
	}

	store := db.NewPGStore(pool)
	if err := store.Queries().ResetLabTables(ctx); err != nil {
		t.Fatalf("reset lab tables failed: %v", err)
	}

	return store, wallet.NewService(store)
}

func TestIntegration_MVCCVisibility(t *testing.T) {
	store, svc := setupIntegrationStore(t)
	ctx := context.Background()

	acc, err := svc.CreateAccount(ctx, "mvcc-alice", 10000)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}

	obs, err := wallet.ObserveMVCCVisibility(ctx, store.Pool(), acc.ID, 5000)
	if err != nil {
		t.Fatalf("ObserveMVCCVisibility: %v", err)
	}

	if obs.AfterTX3.Ctid == obs.InitialRC.Ctid {
		t.Fatalf("expected PostgreSQL MVCC UPDATE to allocate a new tuple ctid, both were %s", obs.AfterTX3.Ctid)
	}
	if obs.SecondRC.BalanceCents != 15000 {
		t.Fatalf("READ COMMITTED should see committed balance 15000, got %d", obs.SecondRC.BalanceCents)
	}
	if obs.SecondRR.BalanceCents != 10000 {
		t.Fatalf("REPEATABLE READ should still see snapshot balance 10000, got %d", obs.SecondRR.BalanceCents)
	}
	t.Logf("MVCC 实测通过: 初始(ctid=%s, xmin=%s, bal=%d) -> TX3更新后(ctid=%s, xmin=%s, bal=%d) -> RC二次读=%d, RR二次读=%d",
		obs.InitialRC.Ctid, obs.InitialRC.Xmin, obs.InitialRC.BalanceCents,
		obs.AfterTX3.Ctid, obs.AfterTX3.Xmin, obs.AfterTX3.BalanceCents,
		obs.SecondRC.BalanceCents, obs.SecondRR.BalanceCents,
	)
}

func TestIntegration_ConcurrencyDeductComparison(t *testing.T) {
	store, svc := setupIntegrationStore(t)
	ctx := context.Background()

	const (
		initialBalance = int64(10000) // ¥100.00
		deductAmount   = int64(1000)  // 每次扣 ¥10.00，理论最多成功 10 次
		workers        = 30           // 30 个并发协程争抢
	)

	// 1) 验证 Naive 先查后改必然触发更新丢失 / 超卖
	t.Run("naive_reproduces_oversell", func(t *testing.T) {
		if err := store.Queries().ResetLabTables(ctx); err != nil {
			t.Fatalf("reset: %v", err)
		}
		acc, err := svc.CreateAccount(ctx, "naive-user", initialBalance)
		if err != nil {
			t.Fatalf("create account: %v", err)
		}

		var successCount atomic.Int64
		startCh := make(chan struct{})
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				<-startCh
				if err := svc.DeductNaive(ctx, acc.ID, deductAmount, fmt.Sprintf("naive-%d", workerID), 20*time.Millisecond); err == nil {
					successCount.Add(1)
				}
			}(i)
		}
		close(startCh)
		wg.Wait()

		finalAcc, err := store.Queries().GetAccount(ctx, acc.ID)
		if err != nil {
			t.Fatalf("get final account: %v", err)
		}
		sumRow, err := store.Queries().SumLedgerByAccount(ctx, acc.ID)
		if err != nil {
			t.Fatalf("sum ledger: %v", err)
		}

		t.Logf("[Naive 复现] 成功扣款=%d次(理论上限10), 账面余额=%d分, 流水扣款总额=%d分",
			successCount.Load(), finalAcc.BalanceCents, -sumRow.TotalDeltaCents)
		if successCount.Load() <= 10 && finalAcc.BalanceCents == initialBalance+sumRow.TotalDeltaCents {
			t.Fatalf("expected naive read-modify-write to reproduce lost update / oversell under 30 concurrency")
		}
	})

	// 2) 验证三种正确并发控制方案均满足：精确 10 次成功、余额为 0、账实 100% 一致
	safeModes := []struct {
		name string
		run  func(accountID int64, workerID int) error
	}{
		{
			name: "pessimistic_for_update",
			run: func(accountID int64, workerID int) error {
				return svc.DeductPessimistic(ctx, accountID, deductAmount, fmt.Sprintf("pessimistic-%d", workerID))
			},
		},
		{
			name: "optimistic_version_cas",
			run: func(accountID int64, workerID int) error {
				_, err := svc.DeductOptimistic(ctx, accountID, deductAmount, fmt.Sprintf("optimistic-%d", workerID), 60)
				return err
			},
		},
		{
			name: "atomic_conditional_update",
			run: func(accountID int64, workerID int) error {
				return svc.DeductAtomic(ctx, accountID, deductAmount, fmt.Sprintf("atomic-%d", workerID))
			},
		},
	}

	for _, mode := range safeModes {
		t.Run(mode.name, func(t *testing.T) {
			if err := store.Queries().ResetLabTables(ctx); err != nil {
				t.Fatalf("reset: %v", err)
			}
			acc, err := svc.CreateAccount(ctx, mode.name+"-user", initialBalance)
			if err != nil {
				t.Fatalf("create account: %v", err)
			}

			var successCount, insufficientCount, otherErrCount atomic.Int64
			startCh := make(chan struct{})
			var wg sync.WaitGroup
			startTime := time.Now()
			for i := range workers {
				wg.Add(1)
				go func(workerID int) {
					defer wg.Done()
					<-startCh
					err := mode.run(acc.ID, workerID)
					switch {
					case err == nil:
						successCount.Add(1)
					case errors.Is(err, wallet.ErrInsufficientBalance):
						insufficientCount.Add(1)
					default:
						otherErrCount.Add(1)
						t.Errorf("unexpected error in %s: %v", mode.name, err)
					}
				}(i)
			}
			close(startCh)
			wg.Wait()
			elapsed := time.Since(startTime)

			finalAcc, err := store.Queries().GetAccount(ctx, acc.ID)
			if err != nil {
				t.Fatalf("get final account: %v", err)
			}
			sumRow, err := store.Queries().SumLedgerByAccount(ctx, acc.ID)
			if err != nil {
				t.Fatalf("sum ledger: %v", err)
			}

			if successCount.Load() != 10 {
				t.Fatalf("[%s] want exactly 10 successes, got %d (insufficient=%d, other=%d)",
					mode.name, successCount.Load(), insufficientCount.Load(), otherErrCount.Load())
			}
			if finalAcc.BalanceCents != 0 {
				t.Fatalf("[%s] want final balance 0, got %d", mode.name, finalAcc.BalanceCents)
			}
			if sumRow.EntryCount != 10 || sumRow.TotalDeltaCents != -initialBalance {
				t.Fatalf("[%s] ledger mismatch: count=%d, delta=%d", mode.name, sumRow.EntryCount, sumRow.TotalDeltaCents)
			}
			t.Logf("[%s] 完美通过: 成功=%d, 余额不足拒绝=%d, 余额=%d分, 流水笔数=%d, 耗时=%v",
				mode.name, successCount.Load(), insufficientCount.Load(), finalAcc.BalanceCents, sumRow.EntryCount, elapsed)
		})
	}
}

func TestIntegration_DeadlockReproductionAndFix(t *testing.T) {
	store, svc := setupIntegrationStore(t)
	ctx := context.Background()

	// 1) 稳定复现双向转账死锁（SQLSTATE 40P01）
	accA, err := svc.CreateAccount(ctx, "deadlock-A", 10000)
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	accB, err := svc.CreateAccount(ctx, "deadlock-B", 10000)
	if err != nil {
		t.Fatalf("create B: %v", err)
	}

	firstLockReady := make(chan struct{}, 2)
	releaseSecondLock := make(chan struct{})

	errCh := make(chan error, 2)
	go func() {
		errCh <- svc.TransferNaiveLockOrder(ctx, accA.ID, accB.ID, 500, func() {
			firstLockReady <- struct{}{}
			<-releaseSecondLock
		})
	}()
	go func() {
		errCh <- svc.TransferNaiveLockOrder(ctx, accB.ID, accA.ID, 500, func() {
			firstLockReady <- struct{}{}
			<-releaseSecondLock
		})
	}()

	// 等待两个事务分别锁住 A 和 B 后，同时放行去抢对方的锁
	<-firstLockReady
	<-firstLockReady
	close(releaseSecondLock)

	err1 := <-errCh
	err2 := <-errCh
	var deadlockCount, okCount int
	for _, e := range []error{err1, err2} {
		switch {
		case e == nil:
			okCount++
		case errors.Is(e, wallet.ErrDeadlockDetected):
			deadlockCount++
			t.Logf("成功复现 PostgreSQL 死锁中断: %v", e)
		default:
			t.Fatalf("unexpected error: %v", e)
		}
	}
	if deadlockCount != 1 || okCount != 1 {
		t.Fatalf("expected 1 deadlock (40P01) + 1 success, got deadlock=%d, ok=%d (err1=%v, err2=%v)", deadlockCount, okCount, err1, err2)
	}

	// 2) 使用固定加锁顺序（TransferOrdered）执行 40 个并发双向转账，验证 0 死锁且总额守恒
	if err := store.Queries().ResetLabTables(ctx); err != nil {
		t.Fatalf("reset: %v", err)
	}
	accA, _ = svc.CreateAccount(ctx, "ordered-A", 10000)
	accB, _ = svc.CreateAccount(ctx, "ordered-B", 10000)

	const pairs = 20
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64
	for range pairs {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh
			if err := svc.TransferOrdered(ctx, accA.ID, accB.ID, 100); err != nil {
				errCount.Add(1)
				t.Errorf("A->B failed: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			<-startCh
			if err := svc.TransferOrdered(ctx, accB.ID, accA.ID, 100); err != nil {
				errCount.Add(1)
				t.Errorf("B->A failed: %v", err)
			}
		}()
	}
	close(startCh)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("TransferOrdered had %d errors", errCount.Load())
	}
	finalA, _ := store.Queries().GetAccount(ctx, accA.ID)
	finalB, _ := store.Queries().GetAccount(ctx, accB.ID)
	if finalA.BalanceCents+finalB.BalanceCents != 20000 {
		t.Fatalf("balance conservation violated: A=%d + B=%d != 20000", finalA.BalanceCents, finalB.BalanceCents)
	}
	t.Logf("固定锁序双向并发转账 40 次全部成功，0 死锁！最终余额: A=%d分, B=%d分, 总额=%d分",
		finalA.BalanceCents, finalB.BalanceCents, finalA.BalanceCents+finalB.BalanceCents)
}
