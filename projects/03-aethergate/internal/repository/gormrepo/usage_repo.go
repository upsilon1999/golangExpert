package gormrepo

import (
	"context"

	"github.com/golangExpert/aethergate/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UsageRepo 是基于 GORM 的计费账本仓储实现。
type UsageRepo struct {
	db *gorm.DB
}

var _ domain.UsageRepository = (*UsageRepo)(nil)

func NewUsageRepo(db *gorm.DB) *UsageRepo {
	return &UsageRepo{db: db}
}

// InsertUsageBatch 幂等批量落账（ON CONFLICT (request_id) DO NOTHING）。
// 即使异步消费重试或消息重放，也不会对同一笔 RequestID 重复计费。
func (r *UsageRepo) InsertUsageBatch(ctx context.Context, records []domain.UsageRecord) error {
	if len(records) == 0 {
		return nil
	}
	models := make([]usageRecordModel, 0, len(records))
	for _, rec := range records {
		models = append(models, usageModelFromDomain(rec))
	}
	err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "request_id"}},
			DoNothing: true,
		}).
		Create(&models).Error
	return mapErr(err)
}

func (r *UsageRepo) ListUsage(ctx context.Context, tenantID string, limit int) ([]domain.UsageRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Order("created_at DESC, id DESC").Limit(limit)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	var models []usageRecordModel
	if err := q.Find(&models).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.UsageRecord, 0, len(models))
	for _, m := range models {
		out = append(out, m.toDomain())
	}
	return out, nil
}

// SummarizeUsage 使用原生聚合 SQL 精确汇总租户账单（展示“80% GORM CRUD + 20% 原生 SQL”生产范式）。
func (r *UsageRepo) SummarizeUsage(ctx context.Context, tenantID string) (domain.UsageSummary, error) {
	type aggRow struct {
		TotalRequests         int64 `gorm:"column:total_requests"`
		TotalPromptTokens     int64 `gorm:"column:total_prompt_tokens"`
		TotalCompletionTokens int64 `gorm:"column:total_completion_tokens"`
		TotalTokens           int64 `gorm:"column:total_tokens"`
		TotalCostMicroUSD     int64 `gorm:"column:total_cost_micro_usd"`
		FallbackRequests      int64 `gorm:"column:fallback_requests"`
		CanceledRequests      int64 `gorm:"column:canceled_requests"`
	}

	var row aggRow
	q := r.db.WithContext(ctx).
		Model(&usageRecordModel{}).
		Select(`
			COUNT(*) AS total_requests,
			COALESCE(SUM(prompt_tokens), 0) AS total_prompt_tokens,
			COALESCE(SUM(completion_tokens), 0) AS total_completion_tokens,
			COALESCE(SUM(total_tokens), 0) AS total_tokens,
			COALESCE(SUM(cost_micro_usd), 0) AS total_cost_micro_usd,
			COALESCE(SUM(CASE WHEN fallback_used THEN 1 ELSE 0 END), 0) AS fallback_requests,
			COALESCE(SUM(CASE WHEN client_canceled THEN 1 ELSE 0 END), 0) AS canceled_requests
		`)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Scan(&row).Error; err != nil {
		return domain.UsageSummary{}, mapErr(err)
	}

	return domain.UsageSummary{
		TenantID:              tenantID,
		TotalRequests:         row.TotalRequests,
		TotalPromptTokens:     row.TotalPromptTokens,
		TotalCompletionTokens: row.TotalCompletionTokens,
		TotalTokens:           row.TotalTokens,
		TotalCostMicroUSD:     row.TotalCostMicroUSD,
		TotalCostUSD:          domain.FormatMicroUSD(row.TotalCostMicroUSD),
		FallbackRequests:      row.FallbackRequests,
		CanceledRequests:      row.CanceledRequests,
	}, nil
}
