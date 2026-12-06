package wallet

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"example.com/lab02-pg-lock-and-sqlc/internal/db"
	"example.com/lab02-pg-lock-and-sqlc/internal/db/sqlc"
)

// Service 演示钱包扣款、转账与并发锁控制。
// 注意：它依赖 db.TxRunner 接口而非具体 *pgxpool.Pool，保持 Clean Architecture 可测试性。
type Service struct {
	store db.TxRunner
}

// NewService 构造钱包领域服务。
func NewService(store db.TxRunner) *Service {
	return &Service{store: store}
}

// CreateAccount 创建一个新的资金账户。
func (s *Service) CreateAccount(ctx context.Context, owner string, initialBalanceCents int64) (sqlc.Account, error) {
	if initialBalanceCents < 0 {
		return sqlc.Account{}, ErrInvalidAmount
	}
	acc, err := s.store.Queries().CreateAccount(ctx, sqlc.CreateAccountParams{
		Owner:        owner,
		BalanceCents: initialBalanceCents,
	})
	if err != nil {
		return sqlc.Account{}, TranslatePGError(err)
	}
	return acc, nil
}

// DeductNaive 【反例教学】天真的“先查后改”扣款（Read-Modify-Write）。
// 即使包在 BEGIN...COMMIT 事务里，在 PostgreSQL 默认 READ COMMITTED 隔离级别下：
// 1. 普通 SELECT 不会加行锁，多个并发协程会同时读到相同的旧 balance_cents；
// 2. 各自通过 if acc.BalanceCents < amount 检查；
// 3. 各自把旧值减去 amount 后覆盖写回，并各自写入一条成功的扣款流水！
// 结果：严重超卖 + 账实不符（Lost Update，更新丢失）！
func (s *Service) DeductNaive(ctx context.Context, accountID, amountCents int64, reason string, artificialDelay time.Duration) error {
	if amountCents <= 0 {
		return ErrInvalidAmount
	}
	return s.store.WithTx(ctx, func(q sqlc.Querier) error {
		acc, err := q.GetAccount(ctx, accountID)
		if err != nil {
			return TranslatePGError(err)
		}
		if acc.BalanceCents < amountCents {
			return ErrInsufficientBalance
		}

		// 模拟真实业务里“查余额之后、写数据库之前”的短暂计算/风控/网络延迟，稳定放大并发窗口
		if artificialDelay > 0 {
			select {
			case <-time.After(artificialDelay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		newBalance := acc.BalanceCents - amountCents
		if _, err := q.UpdateAccountBalanceUnsafe(ctx, sqlc.UpdateAccountBalanceUnsafeParams{
			ID:           accountID,
			BalanceCents: newBalance,
		}); err != nil {
			return TranslatePGError(err)
		}

		if _, err := q.InsertLedgerEntry(ctx, sqlc.InsertLedgerEntryParams{
			AccountID:  accountID,
			DeltaCents: -amountCents,
			Reason:     reason,
		}); err != nil {
			return TranslatePGError(err)
		}
		return nil
	})
}

// DeductPessimistic 【解法 1：悲观行锁】SELECT ... FOR UPDATE。
// 适用场景：高并发热点行、且事务内需要先读出账户做多步复杂校验/关联写表再更新。
// 原理：第一个进入的事务锁住该行，后续事务在 FOR UPDATE 处排队等待；
// 等前一个事务 COMMIT 释放行锁后，排队的事务会立刻读到**最新提交后的余额**（PG EvalPlanQual 机制）。
func (s *Service) DeductPessimistic(ctx context.Context, accountID, amountCents int64, reason string) error {
	if amountCents <= 0 {
		return ErrInvalidAmount
	}
	return s.store.WithTx(ctx, func(q sqlc.Querier) error {
		acc, err := q.GetAccountForUpdate(ctx, accountID)
		if err != nil {
			return TranslatePGError(err)
		}
		if acc.BalanceCents < amountCents {
			return ErrInsufficientBalance
		}

		if _, err := q.AddAccountBalance(ctx, sqlc.AddAccountBalanceParams{
			ID:           accountID,
			BalanceCents: -amountCents,
		}); err != nil {
			return TranslatePGError(err)
		}

		if _, err := q.InsertLedgerEntry(ctx, sqlc.InsertLedgerEntryParams{
			AccountID:  accountID,
			DeltaCents: -amountCents,
			Reason:     reason,
		}); err != nil {
			return TranslatePGError(err)
		}
		return nil
	})
}

// DeductOptimistic 【解法 2：乐观锁（version CAS + 抖动重试）】。
// 适用场景：读多写少、冲突概率较低、或业务需要较长时间思考再提交的场景。
// 原理：不加悲观读锁，先读出当前 balance 与 version，更新时携带 WHERE version = $oldVersion；
// 若受影响行数为 0，说明中途被人抢先改了（或余额已不足），带短暂随机抖动（Jitter）重试。
func (s *Service) DeductOptimistic(ctx context.Context, accountID, amountCents int64, reason string, maxRetries int) (attempts int, err error) {
	if amountCents <= 0 {
		return 0, ErrInvalidAmount
	}
	if maxRetries <= 0 {
		maxRetries = 10
	}

	for attempt := 1; attempt <= maxRetries; attempt++ {
		attempts = attempt
		var retryNeeded bool

		txErr := s.store.WithTx(ctx, func(q sqlc.Querier) error {
			acc, err := q.GetAccount(ctx, accountID)
			if err != nil {
				return TranslatePGError(err)
			}
			if acc.BalanceCents < amountCents {
				return ErrInsufficientBalance
			}

			rowsAffected, err := q.UpdateAccountBalanceOptimistic(ctx, sqlc.UpdateAccountBalanceOptimisticParams{
				ID:           accountID,
				BalanceCents: amountCents,
				Version:      acc.Version,
			})
			if err != nil {
				return TranslatePGError(err)
			}
			if rowsAffected == 0 {
				// 版本号被别的并发事务抢先递增，触发本轮事务回滚并重试
				retryNeeded = true
				return ErrOptimisticConflict
			}

			if _, err := q.InsertLedgerEntry(ctx, sqlc.InsertLedgerEntryParams{
				AccountID:  accountID,
				DeltaCents: -amountCents,
				Reason:     reason,
			}); err != nil {
				return TranslatePGError(err)
			}
			return nil
		})

		if txErr == nil {
			return attempts, nil
		}
		if !retryNeeded {
			// 例如明确余额不足、账户不存在、或 ctx 超时，绝不盲目重试！
			return attempts, txErr
		}

		// 随机退避抖动（2ms ~ 12ms），错开重试洪峰避免“活锁”
		jitter := time.Duration(2+rand.IntN(10)) * time.Millisecond
		select {
		case <-time.After(jitter):
		case <-ctx.Done():
			return attempts, ctx.Err()
		}
	}

	return attempts, fmt.Errorf("%w (attempts=%d)", ErrOptimisticConflict, maxRetries)
}

// DeductAtomic 【解法 3：单 SQL 原子条件更新（单行扣款/扣库存性能王者）】。
// 适用场景：只需校验简单数值条件（如 balance >= amount / stock >= qty）的单行扣减。
// 原理：省掉一次 SELECT FOR UPDATE 网络往返（RTT 减半），PostgreSQL 执行 UPDATE 时自动对目标行加行锁，
// 同一条原子语句内完成余额判断与扣减；若返回 ErrNoRows 再区分“余额不足”还是“账户不存在”。
func (s *Service) DeductAtomic(ctx context.Context, accountID, amountCents int64, reason string) error {
	if amountCents <= 0 {
		return ErrInvalidAmount
	}
	return s.store.WithTx(ctx, func(q sqlc.Querier) error {
		_, err := q.DeductAccountBalanceAtomic(ctx, sqlc.DeductAccountBalanceAtomicParams{
			ID:           accountID,
			BalanceCents: amountCents,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// 精确区分“账户不存在”和“余额不足”
				if _, getErr := q.GetAccount(ctx, accountID); getErr != nil {
					return TranslatePGError(getErr)
				}
				return ErrInsufficientBalance
			}
			return TranslatePGError(err)
		}

		if _, err := q.InsertLedgerEntry(ctx, sqlc.InsertLedgerEntryParams{
			AccountID:  accountID,
			DeltaCents: -amountCents,
			Reason:     reason,
		}); err != nil {
			return TranslatePGError(err)
		}
		return nil
	})
}

// TransferNaiveLockOrder 【死锁反例】按调用者传入的 (fromID -> toID) 任意顺序加行锁。
// 当协程 1 执行 A -> B、同时协程 2 执行 B -> A 时：
// 协程 1 锁住 A 等待 B，协程 2 锁住 B 等待 A -> 形成环形等待 -> PostgreSQL 约 1 秒后报错 40P01！
// 参数 afterFirstLock 用于在测试/演示中对齐两个事务的锁时序，100% 稳定复现死锁。
func (s *Service) TransferNaiveLockOrder(
	ctx context.Context,
	fromID, toID, amountCents int64,
	afterFirstLock func(),
) error {
	if amountCents <= 0 {
		return ErrInvalidAmount
	}
	if fromID == toID {
		return ErrSameAccountTransfer
	}

	return s.store.WithTx(ctx, func(q sqlc.Querier) error {
		fromAcc, err := q.GetAccountForUpdate(ctx, fromID)
		if err != nil {
			return TranslatePGError(err)
		}

		if afterFirstLock != nil {
			afterFirstLock()
		}

		if _, err := q.GetAccountForUpdate(ctx, toID); err != nil {
			return TranslatePGError(err)
		}

		if fromAcc.BalanceCents < amountCents {
			return ErrInsufficientBalance
		}

		if _, err := q.AddAccountBalance(ctx, sqlc.AddAccountBalanceParams{
			ID:           fromID,
			BalanceCents: -amountCents,
		}); err != nil {
			return TranslatePGError(err)
		}
		if _, err := q.AddAccountBalance(ctx, sqlc.AddAccountBalanceParams{
			ID:           toID,
			BalanceCents: amountCents,
		}); err != nil {
			return TranslatePGError(err)
		}
		return nil
	})
}

// TransferOrdered 【防死锁黄金法则】严格按主键升序（minID -> maxID）加行锁！
// 无论并发请求是 A -> B 还是 B -> A，所有事务都必须先抢 id 较小的行，再抢 id 较大的行，
// 从数学上彻底破坏“循环等待”条件，100% 杜绝死锁！
func (s *Service) TransferOrdered(ctx context.Context, fromID, toID, amountCents int64) error {
	if amountCents <= 0 {
		return ErrInvalidAmount
	}
	if fromID == toID {
		return ErrSameAccountTransfer
	}

	return s.store.WithTx(ctx, func(q sqlc.Querier) error {
		firstID, secondID := fromID, toID
		if firstID > secondID {
			firstID, secondID = secondID, firstID
		}

		firstAcc, err := q.GetAccountForUpdate(ctx, firstID)
		if err != nil {
			return TranslatePGError(err)
		}
		secondAcc, err := q.GetAccountForUpdate(ctx, secondID)
		if err != nil {
			return TranslatePGError(err)
		}

		fromAcc := firstAcc
		if fromID == secondID {
			fromAcc = secondAcc
		}
		if fromAcc.BalanceCents < amountCents {
			return ErrInsufficientBalance
		}

		if _, err := q.AddAccountBalance(ctx, sqlc.AddAccountBalanceParams{
			ID:           fromID,
			BalanceCents: -amountCents,
		}); err != nil {
			return TranslatePGError(err)
		}
		if _, err := q.AddAccountBalance(ctx, sqlc.AddAccountBalanceParams{
			ID:           toID,
			BalanceCents: amountCents,
		}); err != nil {
			return TranslatePGError(err)
		}
		return nil
	})
}

// MVCCRowSnapshot 记录某一行在 PostgreSQL 中的物理元组地址（ctid）与创建该版本的事务号（xmin）。
type MVCCRowSnapshot struct {
	BalanceCents int64
	Xmin         string
	Ctid         string
}

// MVCCObservation 记录同一时间点在 READ COMMITTED 与 REPEATABLE READ 下观察到的版本差异。
type MVCCObservation struct {
	InitialRC MVCCRowSnapshot
	InitialRR MVCCRowSnapshot
	AfterTX3  MVCCRowSnapshot
	SecondRC  MVCCRowSnapshot // READ COMMITTED 第二次读：看到新版本（不可重复读）
	SecondRR  MVCCRowSnapshot // REPEATABLE READ 第二次读：仍看到事务开始时的旧快照！
}

// ObserveMVCCVisibility 打开三个并发事务，直观演示 PostgreSQL MVCC 多版本快照与隔离级别差异。
func ObserveMVCCVisibility(ctx context.Context, pool *pgxpool.Pool, accountID int64, deltaCents int64) (MVCCObservation, error) {
	var obs MVCCObservation
	const inspectSQL = `SELECT balance_cents, xmin::text, ctid::text FROM accounts WHERE id = $1`

	// TX1: READ COMMITTED（PostgreSQL 默认隔离级别）
	txRC, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return obs, fmt.Errorf("begin txRC: %w", err)
	}
	defer func() { _ = txRC.Rollback(context.WithoutCancel(ctx)) }()

	// TX2: REPEATABLE READ（事务级一致性快照）
	txRR, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return obs, fmt.Errorf("begin txRR: %w", err)
	}
	defer func() { _ = txRR.Rollback(context.WithoutCancel(ctx)) }()

	// 1. 两个事务先各自读一次（触发 REPEATABLE READ 拍摄第一张快照）
	if err := txRC.QueryRow(ctx, inspectSQL, accountID).Scan(&obs.InitialRC.BalanceCents, &obs.InitialRC.Xmin, &obs.InitialRC.Ctid); err != nil {
		return obs, fmt.Errorf("initial RC read: %w", err)
	}
	if err := txRR.QueryRow(ctx, inspectSQL, accountID).Scan(&obs.InitialRR.BalanceCents, &obs.InitialRR.Xmin, &obs.InitialRR.Ctid); err != nil {
		return obs, fmt.Errorf("initial RR read: %w", err)
	}

	// 2. TX3 独立修改并提交（观察到 ctid 和 xmin 都发生了变化——证明 PG 写了新行版本而非原地覆盖！）
	txWriter, err := pool.Begin(ctx)
	if err != nil {
		return obs, fmt.Errorf("begin txWriter: %w", err)
	}
	defer func() { _ = txWriter.Rollback(context.WithoutCancel(ctx)) }()

	if err := txWriter.QueryRow(ctx,
		`UPDATE accounts SET balance_cents = balance_cents + $2, version = version + 1 WHERE id = $1 RETURNING balance_cents, xmin::text, ctid::text`,
		accountID, deltaCents,
	).Scan(&obs.AfterTX3.BalanceCents, &obs.AfterTX3.Xmin, &obs.AfterTX3.Ctid); err != nil {
		return obs, fmt.Errorf("writer update: %w", err)
	}
	if err := txWriter.Commit(ctx); err != nil {
		return obs, fmt.Errorf("writer commit: %w", err)
	}

	// 3. TX1（RC）与 TX2（RR）各自第二次读取同一行
	if err := txRC.QueryRow(ctx, inspectSQL, accountID).Scan(&obs.SecondRC.BalanceCents, &obs.SecondRC.Xmin, &obs.SecondRC.Ctid); err != nil {
		return obs, fmt.Errorf("second RC read: %w", err)
	}
	if err := txRR.QueryRow(ctx, inspectSQL, accountID).Scan(&obs.SecondRR.BalanceCents, &obs.SecondRR.Xmin, &obs.SecondRR.Ctid); err != nil {
		return obs, fmt.Errorf("second RR read: %w", err)
	}

	return obs, nil
}
