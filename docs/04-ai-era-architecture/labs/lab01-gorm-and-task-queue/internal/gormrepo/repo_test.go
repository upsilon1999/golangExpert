package gormrepo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// noopConnPool 实现 gorm.ConnPool，仅用于离线 DryRun SQL 生成测试，不发起任何网络连接。
type noopConnPool struct{}

func (noopConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) { return nil, nil }
func (noopConnPool) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, nil
}
func (noopConnPool) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, nil
}
func (noopConnPool) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func defaultLabDSN() string {
	if v := os.Getenv("LAB_PG_DSN"); v != "" {
		return v
	}
	return "postgres://postgres:postgres@localhost:5432/aethergate?sslmode=disable"
}

// =============================================================================
// 1. 零外部依赖单元测试（无需启动 Docker，100% 在任何机器秒级通过 + -race 安全）
// =============================================================================

func TestUnit_TranslateError(t *testing.T) {
	tests := []struct {
		name string
		in   error
		want error
	}{
		{name: "nil error", in: nil, want: nil},
		{name: "gorm not found", in: gorm.ErrRecordNotFound, want: domain.ErrTenantNotFound},
		{
			name: "pg duplicate email",
			in:   &pgconn.PgError{Code: "23505", ConstraintName: "uq_lab_gorm_tenants_email_active"},
			want: domain.ErrDuplicateEmail,
		},
		{
			name: "pg duplicate key hash",
			in:   &pgconn.PgError{Code: "23505", ConstraintName: "uq_lab_gorm_api_keys_hash_active"},
			want: domain.ErrDuplicateKeyHash,
		},
		{
			name: "pg check violation quota",
			in:   &pgconn.PgError{Code: "23514", ConstraintName: "lab_gorm_tenants_quota_limit_check"},
			want: domain.ErrInvalidQuota,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TranslateError(tc.in)
			if !errors.Is(got, tc.want) {
				t.Fatalf("TranslateError(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnit_DomainPOMappingIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	po := tenantModel{
		ID:         42,
		Name:       "Acme AI",
		Email:      "ops@acme.example",
		QuotaLimit: 0,
		IsActive:   false,
		CreatedAt:  now,
		UpdatedAt:  now,
		APIKeys: []apiKeyModel{
			{ID: 7, TenantID: 42, Name: "prod-key", KeyPrefix: "sk-ag-", KeyHash: "hash-1", RPM: 120, IsEnabled: true, CreatedAt: now},
		},
	}

	d := toDomainTenant(po)
	if d.ID != 42 || d.QuotaLimit != 0 || d.IsActive != false || len(d.APIKeys) != 1 || d.APIKeys[0].RPM != 120 {
		t.Fatalf("unexpected domain mapping result: %+v", d)
	}
}

// TestUnit_DryRunZeroValueSQLProof 不连数据库，用 GORM DryRun 直接证明：
// 1. Updates(struct{QuotaLimit:0, IsActive:false}) 生成的 SQL 里根本没有 quota_limit 和 is_active！
// 2. Updates(map[string]any{"quota_limit":0, "is_active":false}) 才会正确生成 SET 子句！
// 3. First(&m) 会偷偷附加 ORDER BY id LIMIT 1，而 Take(&m) 只生成 LIMIT 1！
func TestUnit_DryRunZeroValueSQLProof(t *testing.T) {
	dryDB, err := gorm.Open(postgres.New(postgres.Config{
		Conn: noopConnPool{},
	}), &gorm.Config{
		DryRun:                 true,
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatalf("init dry-run gorm failed: %v", err)
	}

	stmtStruct := dryDB.Session(&gorm.Session{DryRun: true}).
		Model(&tenantModel{}).
		Where("id = ?", 1).
		Updates(tenantModel{QuotaLimit: 0, IsActive: false}).Statement

	if strings.Contains(stmtStruct.SQL.String(), "quota_limit") || strings.Contains(stmtStruct.SQL.String(), "is_active") {
		t.Fatalf("expected struct zero values to be skipped, got SQL: %s", stmtStruct.SQL.String())
	}

	stmtMap := dryDB.Session(&gorm.Session{DryRun: true}).
		Model(&tenantModel{}).
		Where("id = ?", 1).
		Updates(map[string]any{"quota_limit": 0, "is_active": false}).Statement

	sqlMap := stmtMap.SQL.String()
	if !strings.Contains(sqlMap, "quota_limit") || !strings.Contains(sqlMap, "is_active") {
		t.Fatalf("expected map zero values in SET clause, got SQL: %s", sqlMap)
	}

	var m1, m2 tenantModel
	sqlFirst := dryDB.Session(&gorm.Session{DryRun: true}).Where("id = ?", 1).First(&m1).Statement.SQL.String()
	sqlTake := dryDB.Session(&gorm.Session{DryRun: true}).Where("id = ?", 1).Take(&m2).Statement.SQL.String()
	if !strings.Contains(sqlFirst, "ORDER BY") {
		t.Fatalf("expected First() to append ORDER BY, got: %s", sqlFirst)
	}
	if strings.Contains(sqlTake, "ORDER BY") {
		t.Fatalf("expected Take() NOT to append ORDER BY, got: %s", sqlTake)
	}
}

// =============================================================================
// 2. 真实 PostgreSQL 集成测试（验证全部 6 大坑与修复方案）
// =============================================================================

func openIntegrationRepo(t *testing.T) (*Repo, *SQLCounterLogger, *gorm.DB) {
	t.Helper()
	ctx := context.Background()
	counter := NewSQLCounterLogger()
	db, err := OpenDB(ctx, defaultLabDSN(), counter)
	if err != nil {
		if os.Getenv("REQUIRE_DOCKER") == "1" {
			t.Fatalf("REQUIRE_DOCKER=1 set, but cannot connect postgres: %v", err)
		}
		t.Skipf("skipping postgres integration test (start infra --profile core to run): %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := InitLabSchema(ctx, db); err != nil {
		t.Fatalf("InitLabSchema failed: %v", err)
	}
	counter.Reset()
	return NewRepo(db), counter, db
}

func TestIntegration_GORM_PitfallsAndFixes(t *testing.T) {
	ctx := context.Background()
	repo, counter, _ := openIntegrationRepo(t)

	// 准备 10 个租户，每个租户 2 个 Key
	var firstTenantID int64
	for i := 1; i <= 10; i++ {
		tenant := &domain.Tenant{
			Name:       fmt.Sprintf("Tenant-%02d", i),
			Email:      fmt.Sprintf("tenant%02d@aethergate.dev", i),
			QuotaLimit: 100000,
			IsActive:   true,
		}
		key := &domain.APIKey{
			Name:      fmt.Sprintf("key-%02d", i),
			KeyPrefix: "sk-ag-",
			KeyHash:   fmt.Sprintf("sha256-hash-%02d", i),
			RPM:       60,
			IsEnabled: true,
		}
		if err := repo.CreateTenantWithKey(ctx, tenant, key); err != nil {
			t.Fatalf("seed tenant %d failed: %v", i, err)
		}
		if i == 1 {
			firstTenantID = tenant.ID
		}
	}

	// --- 验证坑 1：零值更新丢失 vs map 修复 ---
	if err := repo.Pitfall1_ZeroValueUpdateBug(ctx, firstTenantID, 0, false); err != nil {
		t.Fatalf("Pitfall1 call error: %v", err)
	}
	afterBug, err := repo.GetTenantByID(ctx, firstTenantID)
	if err != nil {
		t.Fatalf("GetTenantByID: %v", err)
	}
	if afterBug.QuotaLimit != 100000 || !afterBug.IsActive {
		t.Fatalf("expected Pitfall1 to silently ignore zero values, got quota=%d active=%v", afterBug.QuotaLimit, afterBug.IsActive)
	}

	if err := repo.UpdateQuotaAndStatus(ctx, firstTenantID, 0, false); err != nil {
		t.Fatalf("UpdateQuotaAndStatus fix failed: %v", err)
	}
	afterFix, err := repo.GetTenantByID(ctx, firstTenantID)
	if err != nil {
		t.Fatalf("GetTenantByID after fix: %v", err)
	}
	if afterFix.QuotaLimit != 0 || afterFix.IsActive != false {
		t.Fatalf("expected fix to persist zero values, got quota=%d active=%v", afterFix.QuotaLimit, afterFix.IsActive)
	}

	// --- 验证坑 2：N+1（11 条 SQL）vs Preload（2 条 SQL） ---
	counter.Reset()
	listN1, err := repo.Pitfall2_NPlusOneBug(ctx, 10)
	if err != nil {
		t.Fatalf("Pitfall2_NPlusOneBug: %v", err)
	}
	n1Count := counter.Count()
	if len(listN1) != 10 || n1Count != 11 {
		t.Fatalf("expected 10 tenants & 11 SQLs (1+10 N+1), got tenants=%d sqls=%d", len(listN1), n1Count)
	}

	counter.Reset()
	listPreload, err := repo.ListTenantsWithKeys(ctx, domain.TenantFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListTenantsWithKeys: %v", err)
	}
	preloadCount := counter.Count()
	if len(listPreload) != 10 || preloadCount != 2 {
		t.Fatalf("expected 10 tenants & 2 SQLs with Preload, got tenants=%d sqls=%d", len(listPreload), preloadCount)
	}

	// --- 验证坑 3：事务回调误用外层 r.db 导致脏数据未回滚 ---
	leakedTenant := &domain.Tenant{
		Name:       "Leaked-Tenant",
		Email:      "leaked@aethergate.dev",
		QuotaLimit: 500,
		IsActive:   true,
	}
	if err := repo.Pitfall3_TxEscapeBug(ctx, leakedTenant); err == nil {
		t.Fatalf("expected Pitfall3_TxEscapeBug to return rollback error")
	}
	// 虽然事务返回了 error，但由于误用 r.db，记录居然已经落库！
	if _, err := repo.GetTenantByID(ctx, leakedTenant.ID); err != nil {
		t.Fatalf("expected leaked tenant to exist due to tx escape bug, got err=%v", err)
	}

	// --- 验证坑 4：Find 静默返回空值 vs Take 返回 ErrTenantNotFound ---
	ghost, err := repo.Pitfall4_FindSilentNotFoundBug(ctx, 999999)
	if err != nil || ghost.ID != 0 {
		t.Fatalf("expected Find to return nil err & zero ID, got id=%d err=%v", ghost.ID, err)
	}
	if _, err := repo.GetTenantByID(ctx, 999999); !errors.Is(err, domain.ErrTenantNotFound) {
		t.Fatalf("expected ErrTenantNotFound, got %v", err)
	}

	// --- 验证软删除 + 部分唯一索引：软删后同邮箱允许重新注册 ---
	if err := repo.SoftDeleteTenant(ctx, firstTenantID); err != nil {
		t.Fatalf("SoftDeleteTenant: %v", err)
	}
	reborn := &domain.Tenant{
		Name:       "Tenant-01-Reborn",
		Email:      "tenant01@aethergate.dev",
		QuotaLimit: 5000,
		IsActive:   true,
	}
	if err := repo.CreateTenantWithKey(ctx, reborn, nil); err != nil {
		t.Fatalf("re-creating soft-deleted email with partial unique index failed: %v", err)
	}
}

// =============================================================================
// 3. GORM vs 原生 pgx/v5 真实性能与内存分配对照 Benchmark
// 运行命令：go test -bench=BenchmarkCompare -benchmem ./internal/gormrepo
// =============================================================================

func BenchmarkCompare_GetTenantByID(b *testing.B) {
	ctx := context.Background()
	dsn := defaultLabDSN()

	gormDB, err := OpenDB(ctx, dsn, nil)
	if err != nil {
		b.Skipf("skipping benchmark (postgres unavailable): %v", err)
	}
	defer func() {
		if sqlDB, err := gormDB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()

	if err := InitLabSchema(ctx, gormDB); err != nil {
		b.Fatalf("InitLabSchema: %v", err)
	}
	gormRepo := NewRepo(gormDB)
	seed := &domain.Tenant{Name: "Bench-Tenant", Email: "bench@aethergate.dev", QuotaLimit: 9999, IsActive: true}
	if err := gormRepo.CreateTenantWithKey(ctx, seed, nil); err != nil {
		b.Fatalf("seed: %v", err)
	}

	pgxRepo, err := NewPGXDirectRepo(ctx, dsn)
	if err != nil {
		b.Fatalf("NewPGXDirectRepo: %v", err)
	}
	defer pgxRepo.Close()

	b.Run("GORM_Take", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := gormRepo.GetTenantByID(ctx, seed.ID); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("PGX_Direct_SQLCStyle", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := pgxRepo.GetTenantByID(ctx, seed.ID); err != nil {
				b.Fatal(err)
			}
		}
	})
}
