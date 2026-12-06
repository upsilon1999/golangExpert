package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"example.com/lab02-pg-lock-and-sqlc/internal/db"
	"example.com/lab02-pg-lock-and-sqlc/internal/wallet"
)

func main() {
	mode := flag.String("mode", "all", "实验模式: all | mvcc | naive | pessimistic | optimistic | atomic | deadlock")
	workers := flag.Int("workers", 30, "并发扣款协程数")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cfg := db.DefaultPoolConfig(db.ResolveDatabaseURL())
	cfg.MaxConns = 40
	pool, err := db.NewPool(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ 连接 PostgreSQL 失败: %v\n", err)
		fmt.Fprintln(os.Stderr, "👉 请先在 infra/ 目录启动 core 底座: docker compose --profile core up -d")
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigration(ctx, pool); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 执行嵌入式迁移失败: %v\n", err)
		os.Exit(1)
	}

	store := db.NewPGStore(pool)
	svc := wallet.NewService(store)

	fmt.Printf("✅ 已连接 PostgreSQL (%s)，pool.MaxConns=%d\n", cfg.DatabaseURL, cfg.MaxConns)

	switch *mode {
	case "mvcc":
		runMVCCDemo(ctx, store, svc)
	case "naive":
		runDeductDemo(ctx, store, svc, "naive", *workers)
	case "pessimistic":
		runDeductDemo(ctx, store, svc, "pessimistic", *workers)
	case "optimistic":
		runDeductDemo(ctx, store, svc, "optimistic", *workers)
	case "atomic":
		runDeductDemo(ctx, store, svc, "atomic", *workers)
	case "deadlock":
		runDeadlockDemo(ctx, store, svc)
	case "all":
		runMVCCDemo(ctx, store, svc)
		runDeductDemo(ctx, store, svc, "naive", *workers)
		runDeductDemo(ctx, store, svc, "pessimistic", *workers)
		runDeductDemo(ctx, store, svc, "optimistic", *workers)
		runDeductDemo(ctx, store, svc, "atomic", *workers)
		runDeadlockDemo(ctx, store, svc)
	default:
		fmt.Fprintf(os.Stderr, "未知 mode=%q，可选值: all | mvcc | naive | pessimistic | optimistic | atomic | deadlock\n", *mode)
		os.Exit(2)
	}
}

func runMVCCDemo(ctx context.Context, store *db.PGStore, svc *wallet.Service) {
	fmt.Println("\n==================== [实验 1] MVCC 多版本快照与隔离级别对比 ====================")
	mustReset(ctx, store)
	acc, err := svc.CreateAccount(ctx, "mvcc-demo", 10000)
	mustNoErr(err)

	obs, err := wallet.ObserveMVCCVisibility(ctx, store.Pool(), acc.ID, 5000)
	mustNoErr(err)

	fmt.Printf("1. 初始行版本     : balance=%d分 | xmin=%s | ctid=%s\n", obs.InitialRC.BalanceCents, obs.InitialRC.Xmin, obs.InitialRC.Ctid)
	fmt.Printf("2. TX3 加款提交后 : balance=%d分 | xmin=%s | ctid=%s  <-- 注意 ctid 与 xmin 均变化（写入了新元组版本！）\n",
		obs.AfterTX3.BalanceCents, obs.AfterTX3.Xmin, obs.AfterTX3.Ctid)
	fmt.Printf("3. TX1 (READ COMMITTED) 二次读  : balance=%d分 | ctid=%s  <-- 看到了已提交的新版本（不可重复读）\n",
		obs.SecondRC.BalanceCents, obs.SecondRC.Ctid)
	fmt.Printf("4. TX2 (REPEATABLE READ) 二次读 : balance=%d分 | ctid=%s  <-- 仍然锁定在事务开始时拍下的旧快照！\n",
		obs.SecondRR.BalanceCents, obs.SecondRR.Ctid)
}

func runDeductDemo(ctx context.Context, store *db.PGStore, svc *wallet.Service, mode string, workers int) {
	const (
		initialBalance = int64(10000) // ¥100.00
		deductAmount   = int64(1000)  // 每次扣 ¥10.00
	)
	fmt.Printf("\n==================== [并发扣款对比] 模式=%s | 初始余额=¥100.00 | %d 并发各扣 ¥10.00 ====================\n", mode, workers)
	mustReset(ctx, store)
	acc, err := svc.CreateAccount(ctx, "user-"+mode, initialBalance)
	mustNoErr(err)

	var (
		successCount      atomic.Int64
		insufficientCount atomic.Int64
		conflictCount     atomic.Int64
		totalAttempts     atomic.Int64
	)

	startCh := make(chan struct{})
	var wg sync.WaitGroup
	start := time.Now()
	for i := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			<-startCh
			var opErr error
			switch mode {
			case "naive":
				opErr = svc.DeductNaive(ctx, acc.ID, deductAmount, fmt.Sprintf("naive-%d", workerID), 20*time.Millisecond)
			case "pessimistic":
				opErr = svc.DeductPessimistic(ctx, acc.ID, deductAmount, fmt.Sprintf("pessimistic-%d", workerID))
			case "optimistic":
				att, err := svc.DeductOptimistic(ctx, acc.ID, deductAmount, fmt.Sprintf("optimistic-%d", workerID), 60)
				totalAttempts.Add(int64(att))
				opErr = err
			case "atomic":
				opErr = svc.DeductAtomic(ctx, acc.ID, deductAmount, fmt.Sprintf("atomic-%d", workerID))
			}

			switch {
			case opErr == nil:
				successCount.Add(1)
			case errors.Is(opErr, wallet.ErrInsufficientBalance):
				insufficientCount.Add(1)
			default:
				conflictCount.Add(1)
			}
		}(i)
	}
	close(startCh)
	wg.Wait()
	elapsed := time.Since(start)

	finalAcc, err := store.Queries().GetAccount(ctx, acc.ID)
	mustNoErr(err)
	sumRow, err := store.Queries().SumLedgerByAccount(ctx, acc.ID)
	mustNoErr(err)

	expectedBalance := initialBalance + sumRow.TotalDeltaCents
	status := "✅ 账实完全一致，零超卖"
	if successCount.Load() > 10 || finalAcc.BalanceCents != expectedBalance {
		status = "💥 发生严重超卖 / 更新丢失（账实不符）！"
	}

	fmt.Printf("结果判定    : %s\n", status)
	fmt.Printf("成功扣款    : %d 次（理论上限 10 次） | 余额不足拒绝: %d 次 | 其他失败: %d 次\n",
		successCount.Load(), insufficientCount.Load(), conflictCount.Load())
	fmt.Printf("账面最终余额: %d 分 (¥%.2f) | 流水累计扣出: %d 分 (%d 笔) | 耗时: %v\n",
		finalAcc.BalanceCents, float64(finalAcc.BalanceCents)/100, -sumRow.TotalDeltaCents, sumRow.EntryCount, elapsed)
	if mode == "optimistic" {
		fmt.Printf("乐观锁总重试: %d 次尝试（平均每请求 %.2f 次，高冲突热点行会导致重试放大！）\n",
			totalAttempts.Load(), float64(totalAttempts.Load())/float64(workers))
	}
}

func runDeadlockDemo(ctx context.Context, store *db.PGStore, svc *wallet.Service) {
	fmt.Println("\n==================== [实验 3] 双向转账死锁复现 (40P01) vs 固定锁序彻底修复 ====================")
	mustReset(ctx, store)
	accA, err := svc.CreateAccount(ctx, "Alice", 10000)
	mustNoErr(err)
	accB, err := svc.CreateAccount(ctx, "Bob", 10000)
	mustNoErr(err)

	// Part A: 触发真实死锁
	fmt.Println("-> [阶段 A] 乱序加锁（TX1 锁 A 等 B；TX2 锁 B 等 A），等待 PostgreSQL deadlock_timeout (~1s) 检测...")
	ready := make(chan struct{}, 2)
	goSecond := make(chan struct{})
	errCh := make(chan error, 2)

	t0 := time.Now()
	go func() {
		errCh <- svc.TransferNaiveLockOrder(ctx, accA.ID, accB.ID, 500, func() {
			ready <- struct{}{}
			<-goSecond
		})
	}()
	go func() {
		errCh <- svc.TransferNaiveLockOrder(ctx, accB.ID, accA.ID, 500, func() {
			ready <- struct{}{}
			<-goSecond
		})
	}()
	<-ready
	<-ready
	close(goSecond)

	for i := 1; i <= 2; i++ {
		e := <-errCh
		if e == nil {
			fmt.Printf("   事务 %d: ✅ 成功提交（耗时 %v）\n", i, time.Since(t0))
		} else {
			fmt.Printf("   事务 %d: 💥 被 PostgreSQL 主动牺牲回滚: %v\n", i, e)
		}
	}

	// Part B: 固定主键升序加锁
	fmt.Println("-> [阶段 B] 固定锁序（永远先锁 min(from, to) 再锁 max(from, to)），并发 40 次双向转账...")
	mustReset(ctx, store)
	accA, _ = svc.CreateAccount(ctx, "Alice-Fixed", 10000)
	accB, _ = svc.CreateAccount(ctx, "Bob-Fixed", 10000)

	startCh := make(chan struct{})
	var wg sync.WaitGroup
	var failCount atomic.Int64
	t1 := time.Now()
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh
			if err := svc.TransferOrdered(ctx, accA.ID, accB.ID, 100); err != nil {
				failCount.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			<-startCh
			if err := svc.TransferOrdered(ctx, accB.ID, accA.ID, 100); err != nil {
				failCount.Add(1)
			}
		}()
	}
	close(startCh)
	wg.Wait()

	finalA, _ := store.Queries().GetAccount(ctx, accA.ID)
	finalB, _ := store.Queries().GetAccount(ctx, accB.ID)
	fmt.Printf("   ✅ 40 次双向并发转账完成（失败=%d，耗时=%v）| Alice=%d分, Bob=%d分, 总额守恒=%d分\n",
		failCount.Load(), time.Since(t1), finalA.BalanceCents, finalB.BalanceCents, finalA.BalanceCents+finalB.BalanceCents)
}

func mustReset(ctx context.Context, store *db.PGStore) {
	mustNoErr(store.Queries().ResetLabTables(ctx))
}

func mustNoErr(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ 实验异常终止: %v\n", err)
		os.Exit(1)
	}
}
