package gormrepo

import (
	"errors"
	"fmt"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// =============================================================================
// 未导出持久化对象（PO - Persistent Objects）
// Clean Architecture 核心守则：所有 GORM Tag 与表名绑定严格封闭在 gormrepo 包内，
// 绝不允许 domain 包感知数据库细节。
// =============================================================================

type tenantModel struct {
	ID        string    `gorm:"column:id;primaryKey"`
	Name      string    `gorm:"column:name;not null"`
	RPMLimit  int       `gorm:"column:rpm_limit;not null"`
	TPMLimit  int       `gorm:"column:tpm_limit;not null"`
	IsActive  bool      `gorm:"column:is_active;not null"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

func (tenantModel) TableName() string { return "tenants" }

func (m tenantModel) toDomain() domain.Tenant {
	return domain.Tenant{
		ID:        m.ID,
		Name:      m.Name,
		RPMLimit:  m.RPMLimit,
		TPMLimit:  m.TPMLimit,
		IsActive:  m.IsActive,
		CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt,
	}
}

type apiKeyModel struct {
	ID         int64      `gorm:"column:id;primaryKey;autoIncrement"`
	TenantID   string     `gorm:"column:tenant_id;not null"`
	Name       string     `gorm:"column:name;not null"`
	KeyPrefix  string     `gorm:"column:key_prefix;not null"`
	KeyHash    string     `gorm:"column:key_hash;not null;uniqueIndex"`
	IsActive   bool       `gorm:"column:is_active;not null"`
	LastUsedAt *time.Time `gorm:"column:last_used_at"`
	ExpiresAt  *time.Time `gorm:"column:expires_at"`
	CreatedAt  time.Time  `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt  time.Time  `gorm:"column:updated_at;autoUpdateTime"`
}

func (apiKeyModel) TableName() string { return "api_keys" }

func (m apiKeyModel) toDomain() domain.APIKey {
	return domain.APIKey{
		ID:         m.ID,
		TenantID:   m.TenantID,
		Name:       m.Name,
		KeyPrefix:  m.KeyPrefix,
		KeyHash:    m.KeyHash,
		IsActive:   m.IsActive,
		LastUsedAt: m.LastUsedAt,
		ExpiresAt:  m.ExpiresAt,
		CreatedAt:  m.CreatedAt,
		UpdatedAt:  m.UpdatedAt,
	}
}

type usageRecordModel struct {
	ID               int64     `gorm:"column:id;primaryKey;autoIncrement"`
	RequestID        string    `gorm:"column:request_id;not null;uniqueIndex"`
	TenantID         string    `gorm:"column:tenant_id;not null"`
	APIKeyID         int64     `gorm:"column:api_key_id;not null"`
	Endpoint         string    `gorm:"column:endpoint;not null"`
	Model            string    `gorm:"column:model;not null"`
	Provider         string    `gorm:"column:provider;not null"`
	PromptTokens     int       `gorm:"column:prompt_tokens;not null"`
	CompletionTokens int       `gorm:"column:completion_tokens;not null"`
	TotalTokens      int       `gorm:"column:total_tokens;not null"`
	CostMicroUSD     int64     `gorm:"column:cost_micro_usd;not null"`
	TTFTMs           int64     `gorm:"column:ttft_ms;not null"`
	LatencyMs        int64     `gorm:"column:latency_ms;not null"`
	StatusCode       int       `gorm:"column:status_code;not null"`
	IsStream         bool      `gorm:"column:is_stream;not null"`
	Estimated        bool      `gorm:"column:estimated;not null"`
	ClientCanceled   bool      `gorm:"column:client_canceled;not null"`
	FallbackUsed     bool      `gorm:"column:fallback_used;not null"`
	CreatedAt        time.Time `gorm:"column:created_at;autoCreateTime"`
}

func (usageRecordModel) TableName() string { return "usage_records" }

func usageModelFromDomain(r domain.UsageRecord) usageRecordModel {
	createdAt := r.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return usageRecordModel{
		RequestID:        r.RequestID,
		TenantID:         r.TenantID,
		APIKeyID:         r.APIKeyID,
		Endpoint:         r.Endpoint,
		Model:            r.Model,
		Provider:         r.Provider,
		PromptTokens:     r.PromptTokens,
		CompletionTokens: r.CompletionTokens,
		TotalTokens:      r.TotalTokens,
		CostMicroUSD:     r.CostMicroUSD,
		TTFTMs:           r.TTFTMs,
		LatencyMs:        r.LatencyMs,
		StatusCode:       r.StatusCode,
		IsStream:         r.IsStream,
		Estimated:        r.Estimated,
		ClientCanceled:   r.ClientCanceled,
		FallbackUsed:     r.FallbackUsed,
		CreatedAt:        createdAt,
	}
}

func (m usageRecordModel) toDomain() domain.UsageRecord {
	return domain.UsageRecord{
		ID:               m.ID,
		RequestID:        m.RequestID,
		TenantID:         m.TenantID,
		APIKeyID:         m.APIKeyID,
		Endpoint:         m.Endpoint,
		Model:            m.Model,
		Provider:         m.Provider,
		PromptTokens:     m.PromptTokens,
		CompletionTokens: m.CompletionTokens,
		TotalTokens:      m.TotalTokens,
		CostMicroUSD:     m.CostMicroUSD,
		TTFTMs:           m.TTFTMs,
		LatencyMs:        m.LatencyMs,
		StatusCode:       m.StatusCode,
		IsStream:         m.IsStream,
		Estimated:        m.Estimated,
		ClientCanceled:   m.ClientCanceled,
		FallbackUsed:     m.FallbackUsed,
		CreatedAt:        m.CreatedAt,
	}
}

// mapErr 将 GORM / PostgreSQL pgx 底层错误统一翻译为纯领域哨兵错误。
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation
			return fmt.Errorf("%w: %s", domain.ErrConflict, pgErr.ConstraintName)
		case "23503", "23514": // foreign_key_violation / check_violation
			return fmt.Errorf("%w: %s", domain.ErrInvalidArgument, pgErr.Message)
		}
	}
	return err
}
