package gormrepo

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

func TestMapErrTranslatesGormAndPostgresErrors(t *testing.T) {
	if !errors.Is(mapErr(gorm.ErrRecordNotFound), domain.ErrNotFound) {
		t.Fatalf("expected gorm.ErrRecordNotFound to map to domain.ErrNotFound")
	}

	dupErr := &pgconn.PgError{Code: "23505", ConstraintName: "api_keys_key_hash_key"}
	if !errors.Is(mapErr(dupErr), domain.ErrConflict) {
		t.Fatalf("expected pg 23505 to map to domain.ErrConflict, got %v", mapErr(dupErr))
	}

	checkErr := &pgconn.PgError{Code: "23514", Message: "rpm_limit check violation"}
	if !errors.Is(mapErr(checkErr), domain.ErrInvalidArgument) {
		t.Fatalf("expected pg 23514 to map to domain.ErrInvalidArgument, got %v", mapErr(checkErr))
	}

	if mapErr(nil) != nil {
		t.Fatalf("expected nil error to map to nil")
	}
}

func TestModelToDomainRoundTripIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	orig := domain.UsageRecord{
		RequestID:        "req-123",
		TenantID:         "tenant-demo",
		APIKeyID:         7,
		Endpoint:         "/v1/chat/completions",
		Model:            "gpt-4o-mini",
		Provider:         "mock-primary",
		PromptTokens:     20,
		CompletionTokens: 35,
		TotalTokens:      55,
		CostMicroUSD:     24,
		TTFTMs:           45,
		LatencyMs:        310,
		StatusCode:       200,
		IsStream:         true,
		Estimated:        false,
		ClientCanceled:   false,
		FallbackUsed:     true,
		CreatedAt:        now,
	}

	po := usageModelFromDomain(orig)
	got := po.toDomain()

	if got.RequestID != orig.RequestID || got.CostMicroUSD != orig.CostMicroUSD || !got.FallbackUsed {
		t.Fatalf("round-trip mismatch: got=%+v orig=%+v", got, orig)
	}
}

// TestGormPostgresIntegration 仅在本地 Docker PostgreSQL (:5432 aethergate 库) 在线时执行，
// 真实端到端验证：SQL 迁移、种子 Key 鉴权、GORM 零值更新（is_active=false）、幂等微批落账与聚合。
func TestGormPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("AETHERGATE_PG_DSN")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@127.0.0.1:5432/aethergate?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	db, err := OpenDB(ctx, dsn, nil)
	if err != nil {
		t.Skipf("PostgreSQL not reachable locally, skipping integration test: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		// 使用 t.Cleanup（LIFO 逆序执行），确保后注册的测试数据 DELETE 先于 sqlDB.Close() 执行！
		t.Cleanup(func() { _ = sqlDB.Close() })
	}

	if err := RunMigrations(ctx, db); err != nil {
		t.Fatalf("RunMigrations failed: %v", err)
	}
	if err := SeedDemoKeys(ctx, db); err != nil {
		t.Fatalf("SeedDemoKeys failed: %v", err)
	}

	tenantRepo := NewTenantRepo(db)
	usageRepo := NewUsageRepo(db)

	// 1. 演示 Key 鉴权验证
	id, err := tenantRepo.AuthenticateKey(ctx, domain.HashAPIKey(DemoStandardAPIKey))
	if err != nil || id.Tenant.ID != "tenant-demo" {
		t.Fatalf("expected demo key auth success, got id=%+v err=%v", id, err)
	}

	// 2. 创建临时租户并测试“零值更新（is_active=false, rpm_limit=0）”不丢失
	tmpTenantID := "t-it-" + uuid.NewString()[:8]
	t.Cleanup(func() {
		_ = db.WithContext(context.Background()).Exec("DELETE FROM tenants WHERE id = ?", tmpTenantID).Error
	})
	_, err = tenantRepo.CreateTenant(ctx, domain.Tenant{
		ID: tmpTenantID, Name: "IT Tenant", RPMLimit: 10, TPMLimit: 1000, IsActive: true,
	})
	if err != nil {
		t.Fatalf("CreateTenant failed: %v", err)
	}
	zero := 0
	inactive := false
	updated, err := tenantRepo.UpdateTenantQuota(ctx, tmpTenantID, domain.TenantQuotaPatch{
		RPMLimit: &zero,
		IsActive: &inactive,
	})
	if err != nil || updated.RPMLimit != 0 || updated.IsActive {
		t.Fatalf("zero-value update lost! updated=%+v err=%v", updated, err)
	}

	// 3. 幂等批量写账（同一 RequestID 写两次，最终只记 1 笔）
	reqID := "it-req-" + uuid.NewString()
	rec := domain.UsageRecord{
		RequestID:        reqID,
		TenantID:         tmpTenantID,
		Endpoint:         "/v1/chat/completions",
		Model:            "gpt-4o-mini",
		Provider:         "mock-primary",
		PromptTokens:     12,
		CompletionTokens: 18,
		TotalTokens:      30,
		CostMicroUSD:     15,
		StatusCode:       200,
	}
	if err := usageRepo.InsertUsageBatch(ctx, []domain.UsageRecord{rec, rec}); err != nil {
		t.Fatalf("InsertUsageBatch failed: %v", err)
	}
	sum, err := usageRepo.SummarizeUsage(ctx, tmpTenantID)
	if err != nil || sum.TotalRequests != 1 || sum.TotalCostMicroUSD != 15 {
		t.Fatalf("expected 1 deduplicated usage record with 15 MicroUSD, got %+v err=%v", sum, err)
	}
}
