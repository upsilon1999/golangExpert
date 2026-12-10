package domain

import "context"

// TenantRepository 定义租户与 API Key 控制面仓储契约（倒置依赖：领域层定义接口，gormrepo 实现）。
type TenantRepository interface {
	// AuthenticateKey 通过 SHA-256 哈希查询 API Key 及其所属租户，用于鉴权中间件。
	AuthenticateKey(ctx context.Context, keyHash string) (AuthIdentity, error)
	// TouchKeyLastUsed 异步或轻量更新 API Key 最近使用时间（不阻塞核心请求）。
	TouchKeyLastUsed(ctx context.Context, keyID int64) error

	GetTenant(ctx context.Context, tenantID string) (Tenant, error)
	ListTenants(ctx context.Context) ([]Tenant, error)
	CreateTenant(ctx context.Context, t Tenant) (Tenant, error)
	UpdateTenantQuota(ctx context.Context, tenantID string, patch TenantQuotaPatch) (Tenant, error)

	CreateAPIKey(ctx context.Context, k APIKey) (APIKey, error)
	ListAPIKeys(ctx context.Context, tenantID string) ([]APIKey, error)
	SetAPIKeyActive(ctx context.Context, keyID int64, active bool) (APIKey, error)
}

// UsageRepository 定义计费账本持久化与查询契约。
type UsageRepository interface {
	// InsertUsageBatch 幂等批量写入计费记录（按 request_id 冲突忽略，保证不重复记账）。
	InsertUsageBatch(ctx context.Context, records []UsageRecord) error
	ListUsage(ctx context.Context, tenantID string, limit int) ([]UsageRecord, error)
	SummarizeUsage(ctx context.Context, tenantID string) (UsageSummary, error)
}

// QuotaLimiter 抽象“两阶段 RPM + TPM 限流（预扣 Reserve + 流后回补 Reconcile）”。
type QuotaLimiter interface {
	Reserve(ctx context.Context, tenantID string, estimatedTokens int, policy QuotaPolicy) (QuotaDecision, error)
	Reconcile(ctx context.Context, res QuotaReservation, actualTokens int) error
}

// BillingRecorder 抽象异步非阻塞计费投递接口。
type BillingRecorder interface {
	Enqueue(rec UsageRecord) bool
}
