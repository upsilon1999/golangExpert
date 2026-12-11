package memrepo

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/repository/gormrepo"
)

// Store 是并发安全的纯内存仓储，同时实现 TenantRepository 与 UsageRepository。
// 用途：
//  1. 支撑全套零外设 `-race` 单元测试与 Gin HTTP 端到端集成测试；
//  2. 允许未启动 Docker 的学员通过 `AETHERGATE_STORE_MODE=memory` 3 秒启动完整网关体验。
type Store struct {
	mu          sync.RWMutex
	tenants     map[string]domain.Tenant
	keysByID    map[int64]domain.APIKey
	keyIDByHash map[string]int64
	nextKeyID   int64

	usageRecords []domain.UsageRecord
	seenReqID    map[string]struct{}
	nextUsageID  int64

	phaseB *ragAgentState
}

var (
	_ domain.TenantRepository = (*Store)(nil)
	_ domain.UsageRepository  = (*Store)(nil)
)

// NewStore 创建内存仓储并自动初始化与 SQL 迁移一致的两套演示租户与演示 API Key。
func NewStore() *Store {
	s := &Store{
		tenants:     make(map[string]domain.Tenant),
		keysByID:    make(map[int64]domain.APIKey),
		keyIDByHash: make(map[string]int64),
		seenReqID:   make(map[string]struct{}),
	}
	now := time.Now().UTC()
	s.tenants["tenant-demo"] = domain.Tenant{
		ID:        "tenant-demo",
		Name:      "Demo Standard Tenant",
		RPMLimit:  60,
		TPMLimit:  100000,
		IsActive:  true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.tenants["tenant-tight"] = domain.Tenant{
		ID:        "tenant-tight",
		Name:      "Tight Quota Lab Tenant",
		RPMLimit:  3,
		TPMLimit:  600,
		IsActive:  true,
		CreatedAt: now,
		UpdatedAt: now,
	}

	_, _ = s.CreateAPIKey(context.Background(), domain.APIKey{
		TenantID:  "tenant-demo",
		Name:      "Demo Standard Key",
		KeyPrefix: domain.KeyDisplayPrefix(gormrepo.DemoStandardAPIKey),
		KeyHash:   domain.HashAPIKey(gormrepo.DemoStandardAPIKey),
		IsActive:  true,
	})
	_, _ = s.CreateAPIKey(context.Background(), domain.APIKey{
		TenantID:  "tenant-tight",
		Name:      "Tight Quota Lab Key (RPM=3, TPM=600)",
		KeyPrefix: domain.KeyDisplayPrefix(gormrepo.DemoTightAPIKey),
		KeyHash:   domain.HashAPIKey(gormrepo.DemoTightAPIKey),
		IsActive:  true,
	})
	return s
}

func (s *Store) AuthenticateKey(_ context.Context, keyHash string) (domain.AuthIdentity, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keyID, ok := s.keyIDByHash[keyHash]
	if !ok {
		return domain.AuthIdentity{}, domain.ErrNotFound
	}
	k := s.keysByID[keyID]
	t, ok := s.tenants[k.TenantID]
	if !ok {
		return domain.AuthIdentity{}, domain.ErrNotFound
	}
	return domain.AuthIdentity{Tenant: t, APIKey: k}, nil
}

func (s *Store) TouchKeyLastUsed(_ context.Context, keyID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.keysByID[keyID]
	if !ok {
		return domain.ErrNotFound
	}
	now := time.Now().UTC()
	k.LastUsedAt = &now
	k.UpdatedAt = now
	s.keysByID[keyID] = k
	return nil
}

func (s *Store) GetTenant(_ context.Context, tenantID string) (domain.Tenant, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tenants[tenantID]
	if !ok {
		return domain.Tenant{}, domain.ErrNotFound
	}
	return t, nil
}

func (s *Store) ListTenants(_ context.Context) ([]domain.Tenant, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.Tenant, 0, len(s.tenants))
	for _, t := range s.tenants {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) CreateTenant(_ context.Context, t domain.Tenant) (domain.Tenant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tenants[t.ID]; exists {
		return domain.Tenant{}, domain.ErrConflict
	}
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	s.tenants[t.ID] = t
	return t, nil
}

func (s *Store) UpdateTenantQuota(_ context.Context, tenantID string, patch domain.TenantQuotaPatch) (domain.Tenant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tenants[tenantID]
	if !ok {
		return domain.Tenant{}, domain.ErrNotFound
	}
	if patch.RPMLimit != nil {
		if *patch.RPMLimit < 0 {
			return domain.Tenant{}, fmt.Errorf("%w: rpm_limit must be >= 0", domain.ErrInvalidArgument)
		}
		t.RPMLimit = *patch.RPMLimit
	}
	if patch.TPMLimit != nil {
		if *patch.TPMLimit < 0 {
			return domain.Tenant{}, fmt.Errorf("%w: tpm_limit must be >= 0", domain.ErrInvalidArgument)
		}
		t.TPMLimit = *patch.TPMLimit
	}
	if patch.IsActive != nil {
		t.IsActive = *patch.IsActive
	}
	t.UpdatedAt = time.Now().UTC()
	s.tenants[tenantID] = t
	return t, nil
}

func (s *Store) CreateAPIKey(_ context.Context, k domain.APIKey) (domain.APIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tenants[k.TenantID]; !ok {
		return domain.APIKey{}, fmt.Errorf("%w: tenant not found", domain.ErrInvalidArgument)
	}
	if _, dup := s.keyIDByHash[k.KeyHash]; dup {
		return domain.APIKey{}, domain.ErrConflict
	}
	s.nextKeyID++
	now := time.Now().UTC()
	k.ID = s.nextKeyID
	k.CreatedAt = now
	k.UpdatedAt = now
	s.keysByID[k.ID] = k
	s.keyIDByHash[k.KeyHash] = k.ID
	return k, nil
}

func (s *Store) ListAPIKeys(_ context.Context, tenantID string) ([]domain.APIKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.APIKey, 0, len(s.keysByID))
	for _, k := range s.keysByID {
		if tenantID == "" || k.TenantID == tenantID {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) SetAPIKeyActive(_ context.Context, keyID int64, active bool) (domain.APIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.keysByID[keyID]
	if !ok {
		return domain.APIKey{}, domain.ErrNotFound
	}
	k.IsActive = active
	k.UpdatedAt = time.Now().UTC()
	s.keysByID[keyID] = k
	return k, nil
}

func (s *Store) InsertUsageBatch(_ context.Context, records []domain.UsageRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range records {
		if _, dup := s.seenReqID[rec.RequestID]; dup {
			continue
		}
		s.seenReqID[rec.RequestID] = struct{}{}
		s.nextUsageID++
		rec.ID = s.nextUsageID
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = time.Now().UTC()
		}
		s.usageRecords = append(s.usageRecords, rec)
	}
	return nil
}

func (s *Store) ListUsage(_ context.Context, tenantID string, limit int) ([]domain.UsageRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]domain.UsageRecord, 0, limit)
	for i := len(s.usageRecords) - 1; i >= 0 && len(out) < limit; i-- {
		rec := s.usageRecords[i]
		if tenantID == "" || rec.TenantID == tenantID {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (s *Store) SummarizeUsage(_ context.Context, tenantID string) (domain.UsageSummary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sum domain.UsageSummary
	sum.TenantID = tenantID
	for _, rec := range s.usageRecords {
		if tenantID != "" && rec.TenantID != tenantID {
			continue
		}
		sum.TotalRequests++
		sum.TotalPromptTokens += int64(rec.PromptTokens)
		sum.TotalCompletionTokens += int64(rec.CompletionTokens)
		sum.TotalTokens += int64(rec.TotalTokens)
		sum.TotalCostMicroUSD += rec.CostMicroUSD
		if rec.FallbackUsed {
			sum.FallbackRequests++
		}
		if rec.ClientCanceled {
			sum.CanceledRequests++
		}
	}
	sum.TotalCostUSD = domain.FormatMicroUSD(sum.TotalCostMicroUSD)
	return sum, nil
}
