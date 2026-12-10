package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/gormrepo"
)

func main() {
	defaultDSN := os.Getenv("LAB_PG_DSN")
	if defaultDSN == "" {
		defaultDSN = "postgres://postgres:postgres@localhost:5432/aethergate?sslmode=disable"
	}
	dsn := flag.String("dsn", defaultDSN, "PostgreSQL DSN (默认连接 infra/ 的 aethergate 库)")
	benchIter := flag.Int("bench-n", 300, "GORM vs pgx/v5 单条点查对照次数")
	flag.Parse()

	ctx := context.Background()
	counter := gormrepo.NewSQLCounterLogger()

	db, err := gormrepo.OpenDB(ctx, *dsn, counter)
	if err != nil {
		log.Fatalf("❌ 连接 PostgreSQL 失败（请确认已在 infra/ 运行 docker compose --profile core up -d）: %v", err)
	}
	defer func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()

	if err := gormrepo.InitLabSchema(ctx, db); err != nil {
		log.Fatalf("❌ 初始化实验表结构失败: %v", err)
	}
	repo := gormrepo.NewRepo(db)

	fmt.Println("==================================================================")
	fmt.Println("  Stage 4A Mini-Lab 1A：GORM 生产 6 大血坑现形记 + pgx 性能对照")
	fmt.Println("==================================================================")

	// 准备 20 个租户（每个配 1 个 API Key）
	var targetID int64
	for i := 1; i <= 20; i++ {
		t := &domain.Tenant{
			Name:       fmt.Sprintf("AI-Team-%02d", i),
			Email:      fmt.Sprintf("team%02d@aethergate.dev", i),
			QuotaLimit: 50000,
			IsActive:   true,
		}
		k := &domain.APIKey{
			Name:      fmt.Sprintf("default-key-%02d", i),
			KeyPrefix: "sk-ag-",
			KeyHash:   fmt.Sprintf("hash-%02d", i),
			RPM:       120,
			IsEnabled: true,
		}
		if err := repo.CreateTenantWithKey(ctx, t, k); err != nil {
			log.Fatalf("seed failed: %v", err)
		}
		if i == 1 {
			targetID = t.ID
		}
	}

	// 1. 坑 1：零值更新丢失
	fmt.Println("\n[实验 1] GORM 零值更新丢失坑（目标：把 QuotaLimit 改成 0、IsActive 改成 false）")
	_ = repo.Pitfall1_ZeroValueUpdateBug(ctx, targetID, 0, false)
	t1, _ := repo.GetTenantByID(ctx, targetID)
	fmt.Printf("  ❌ 错误写法 Updates(struct) 后查询结果：QuotaLimit=%d, IsActive=%v（零值被静默忽略！）\n",
		t1.QuotaLimit, t1.IsActive)

	_ = repo.UpdateQuotaAndStatus(ctx, targetID, 0, false)
	t2, _ := repo.GetTenantByID(ctx, targetID)
	fmt.Printf("  ✅ 正确写法 Updates(map)    后查询结果：QuotaLimit=%d, IsActive=%v（零值成功落库！）\n",
		t2.QuotaLimit, t2.IsActive)

	// 2. 坑 2：N+1 查询雪崩
	fmt.Println("\n[实验 2] N+1 查询雪崩 vs 显式 Preload 批量 IN 查询（查询 20 个租户及其 API Keys）")
	counter.Reset()
	_, _ = repo.Pitfall2_NPlusOneBug(ctx, 20)
	n1SQLs := counter.Count()
	fmt.Printf("  ❌ 循环懒查询发出 SQL 总数：%d 条（1 条查租户 + 20 条逐个查 Key = N+1！）\n", n1SQLs)

	counter.Reset()
	_, _ = repo.ListTenantsWithKeys(ctx, domain.TenantFilter{Limit: 20})
	preloadSQLs := counter.Count()
	fmt.Printf("  ✅ 显式 Preload 发出 SQL 总数：%d 条（1 条查租户 + 1 条 WHERE tenant_id IN (...)！）\n", preloadSQLs)

	// 3. 坑 3：事务回调误用外层 r.db 导致脏数据未回滚
	fmt.Println("\n[实验 3] 事务句柄逃逸坑（Transaction 回调中误用外层 r.db 而非 tx）")
	ghost := &domain.Tenant{Name: "Ghost-Tenant", Email: "ghost@aethergate.dev", QuotaLimit: 100, IsActive: true}
	txErr := repo.Pitfall3_TxEscapeBug(ctx, ghost)
	foundGhost, findErr := repo.GetTenantByID(ctx, ghost.ID)
	fmt.Printf("  事务回调返回错误: %v\n", txErr)
	if findErr == nil {
		fmt.Printf("  ❌ 灾难现场：尽管事务已回滚，租户 ID=%d (%s) 依然永久残留在数据库里！\n", foundGhost.ID, foundGhost.Email)
	}

	// 4. 坑 4：Find 静默吞掉 NotFound vs Take 返回领域错误
	fmt.Println("\n[实验 4] 查询不存在主键 (ID=999999)：Find 静默返回零值 vs Take 明确报错")
	emptyObj, errFind := repo.Pitfall4_FindSilentNotFoundBug(ctx, 999999)
	fmt.Printf("  ❌ Find(&m) 返回: err=%v, tenant.ID=%d（零值空壳，调用方极易误以为查到了！）\n", errFind, emptyObj.ID)
	_, errTake := repo.GetTenantByID(ctx, 999999)
	fmt.Printf("  ✅ Take(&m) 返回: err=%v, errors.Is(ErrTenantNotFound)=%v\n", errTake, errors.Is(errTake, domain.ErrTenantNotFound))

	// 5. 软删除 + PostgreSQL 部分唯一索引
	fmt.Println("\n[实验 5] 软删除与部分唯一索引（WHERE deleted_at IS NULL）")
	if err := repo.SoftDeleteTenant(ctx, targetID); err != nil {
		log.Fatalf("soft delete failed: %v", err)
	}
	reborn := &domain.Tenant{Name: "AI-Team-01-Reborn", Email: "team01@aethergate.dev", QuotaLimit: 80000, IsActive: true}
	if err := repo.CreateTenantWithKey(ctx, reborn, nil); err != nil {
		log.Fatalf("re-register soft-deleted email failed: %v", err)
	}
	fmt.Printf("  ✅ 旧租户 ID=%d 软删除后，同邮箱 %s 重新注册成功，新 ID=%d（无 23505 唯一冲突！）\n",
		targetID, reborn.Email, reborn.ID)

	// 6. 同表同查询耗时对照：GORM vs 原生 pgx/v5 (sqlc 风格)
	fmt.Printf("\n[实验 6] 同表主键点查 %d 次耗时对照（GORM vs 原生 pgx/v5）\n", *benchIter)
	pgxRepo, err := gormrepo.NewPGXDirectRepo(ctx, *dsn)
	if err != nil {
		log.Fatalf("init pgx repo failed: %v", err)
	}
	defer pgxRepo.Close()

	// 预热 1 次
	_, _ = repo.GetTenantByID(ctx, reborn.ID)
	_, _ = pgxRepo.GetTenantByID(ctx, reborn.ID)

	startGORM := time.Now()
	for i := 0; i < *benchIter; i++ {
		if _, err := repo.GetTenantByID(ctx, reborn.ID); err != nil {
			log.Fatalf("gorm bench err: %v", err)
		}
	}
	gormCost := time.Since(startGORM)

	startPGX := time.Now()
	for i := 0; i < *benchIter; i++ {
		if _, err := pgxRepo.GetTenantByID(ctx, reborn.ID); err != nil {
			log.Fatalf("pgx bench err: %v", err)
		}
	}
	pgxCost := time.Since(startPGX)

	fmt.Printf("  GORM Take         (%d 次): 总耗时 %v (单次均耗 %v)\n", *benchIter, gormCost, gormCost/time.Duration(*benchIter))
	fmt.Printf("  pgx/v5 (sqlc 风格) (%d 次): 总耗时 %v (单次均耗 %v)\n", *benchIter, pgxCost, pgxCost/time.Duration(*benchIter))
	fmt.Println("  💡 提示：运行 `go test -bench=BenchmarkCompare -benchmem ./internal/gormrepo` 可查看精确的 allocs/op 堆内存分配对比！")
}
