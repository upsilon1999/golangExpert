package gormrepo

import (
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"gorm.io/gorm"
)

// tenantModel 是严格隔离在 Repository 层的持久化对象（PO, Persistence Object）。
// 注意：它是包内未导出结构体（小写开头），外部 Service/Handler 根本无法引用，
// 从编译期彻底阻断 GORM 模型向领域层和 HTTP JSON 响应泄漏！
type tenantModel struct {
	ID         int64          `gorm:"column:id;primaryKey;autoIncrement"`
	Name       string         `gorm:"column:name;type:varchar(120);not null"`
	Email      string         `gorm:"column:email;type:varchar(180);not null"`
	QuotaLimit int64          `gorm:"column:quota_limit;not null"`
	IsActive   bool           `gorm:"column:is_active;not null"`
	CreatedAt  time.Time      `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt  time.Time      `gorm:"column:updated_at;autoUpdateTime"`
	DeletedAt  gorm.DeletedAt `gorm:"column:deleted_at;index"`

	// 关联字段仅在显式 Preload 时填充，绝不依赖“隐式全局 Preload”
	APIKeys []apiKeyModel `gorm:"foreignKey:TenantID;references:ID"`
}

// TableName 显式声明表名，避免 GORM 英文复数化规则在特殊词上带来意外。
func (tenantModel) TableName() string {
	return "lab_gorm_tenants"
}

type apiKeyModel struct {
	ID        int64          `gorm:"column:id;primaryKey;autoIncrement"`
	TenantID  int64          `gorm:"column:tenant_id;not null;index"`
	Name      string         `gorm:"column:name;type:varchar(120);not null"`
	KeyPrefix string         `gorm:"column:key_prefix;type:varchar(24);not null"`
	KeyHash   string         `gorm:"column:key_hash;type:varchar(128);not null"`
	RPM       int            `gorm:"column:rpm;not null"`
	IsEnabled bool           `gorm:"column:is_enabled;not null"`
	CreatedAt time.Time      `gorm:"column:created_at;autoCreateTime"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index"`
}

func (apiKeyModel) TableName() string {
	return "lab_gorm_api_keys"
}

// toDomainTenant 将持久化对象显式转换为纯领域实体（零反射、清晰可审计）。
func toDomainTenant(m tenantModel) domain.Tenant {
	keys := make([]domain.APIKey, 0, len(m.APIKeys))
	for _, k := range m.APIKeys {
		keys = append(keys, toDomainAPIKey(k))
	}
	return domain.Tenant{
		ID:         m.ID,
		Name:       m.Name,
		Email:      m.Email,
		QuotaLimit: m.QuotaLimit,
		IsActive:   m.IsActive,
		CreatedAt:  m.CreatedAt,
		UpdatedAt:  m.UpdatedAt,
		APIKeys:    keys,
	}
}

func toDomainAPIKey(m apiKeyModel) domain.APIKey {
	return domain.APIKey{
		ID:        m.ID,
		TenantID:  m.TenantID,
		Name:      m.Name,
		KeyPrefix: m.KeyPrefix,
		KeyHash:   m.KeyHash,
		RPM:       m.RPM,
		IsEnabled: m.IsEnabled,
		CreatedAt: m.CreatedAt,
	}
}

func fromDomainTenant(t *domain.Tenant) tenantModel {
	return tenantModel{
		ID:         t.ID,
		Name:       t.Name,
		Email:      t.Email,
		QuotaLimit: t.QuotaLimit,
		IsActive:   t.IsActive,
	}
}

func fromDomainAPIKey(k *domain.APIKey) apiKeyModel {
	return apiKeyModel{
		ID:        k.ID,
		TenantID:  k.TenantID,
		Name:      k.Name,
		KeyPrefix: k.KeyPrefix,
		KeyHash:   k.KeyHash,
		RPM:       k.RPM,
		IsEnabled: k.IsEnabled,
	}
}
