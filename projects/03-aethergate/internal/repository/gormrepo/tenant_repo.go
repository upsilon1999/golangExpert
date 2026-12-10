package gormrepo

import (
	"context"
	"fmt"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"gorm.io/gorm"
)

// TenantRepo 是基于 GORM 的租户与 API Key 仓储实现。
type TenantRepo struct {
	db *gorm.DB
}

var _ domain.TenantRepository = (*TenantRepo)(nil)

func NewTenantRepo(db *gorm.DB) *TenantRepo {
	return &TenantRepo{db: db}
}

// AuthenticateKey 根据 SHA-256 哈希查询 API Key 及其租户。
// 使用 Take(&m) 而非 Find(&m)，防止记录不存在时静默返回 nil + 空结构体！
func (r *TenantRepo) AuthenticateKey(ctx context.Context, keyHash string) (domain.AuthIdentity, error) {
	var keyM apiKeyModel
	if err := r.db.WithContext(ctx).Where("key_hash = ?", keyHash).Take(&keyM).Error; err != nil {
		return domain.AuthIdentity{}, mapErr(err)
	}

	var tenantM tenantModel
	if err := r.db.WithContext(ctx).Where("id = ?", keyM.TenantID).Take(&tenantM).Error; err != nil {
		return domain.AuthIdentity{}, mapErr(err)
	}

	return domain.AuthIdentity{
		Tenant: tenantM.toDomain(),
		APIKey: keyM.toDomain(),
	}, nil
}

func (r *TenantRepo) TouchKeyLastUsed(ctx context.Context, keyID int64) error {
	now := time.Now().UTC()
	return mapErr(r.db.WithContext(ctx).
		Model(&apiKeyModel{}).
		Where("id = ?", keyID).
		Updates(map[string]any{
			"last_used_at": now,
			"updated_at":   now,
		}).Error)
}

func (r *TenantRepo) GetTenant(ctx context.Context, tenantID string) (domain.Tenant, error) {
	var m tenantModel
	if err := r.db.WithContext(ctx).Where("id = ?", tenantID).Take(&m).Error; err != nil {
		return domain.Tenant{}, mapErr(err)
	}
	return m.toDomain(), nil
}

func (r *TenantRepo) ListTenants(ctx context.Context) ([]domain.Tenant, error) {
	var models []tenantModel
	if err := r.db.WithContext(ctx).Order("created_at ASC").Find(&models).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.Tenant, 0, len(models))
	for _, m := range models {
		out = append(out, m.toDomain())
	}
	return out, nil
}

func (r *TenantRepo) CreateTenant(ctx context.Context, t domain.Tenant) (domain.Tenant, error) {
	m := tenantModel{
		ID:       t.ID,
		Name:     t.Name,
		RPMLimit: t.RPMLimit,
		TPMLimit: t.TPMLimit,
		IsActive: t.IsActive,
	}
	// 注意：当 t.IsActive == false 时，GORM Create 若字段带 default:true 容易被覆盖，
	// 因此 PO 上故意不写 default tag，确保 Go 显式布尔值原样入库！
	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		return domain.Tenant{}, mapErr(err)
	}
	return m.toDomain(), nil
}

// UpdateTenantQuota 使用 map[string]any 显式更新，彻底规避 GORM 结构体零值更新丢失坑
// （例如把 rpm_limit 设为 0 或把 is_active 设为 false 时必须生效！）。
func (r *TenantRepo) UpdateTenantQuota(ctx context.Context, tenantID string, patch domain.TenantQuotaPatch) (domain.Tenant, error) {
	updates := map[string]any{
		"updated_at": time.Now().UTC(),
	}
	if patch.RPMLimit != nil {
		if *patch.RPMLimit < 0 {
			return domain.Tenant{}, fmt.Errorf("%w: rpm_limit must be >= 0", domain.ErrInvalidArgument)
		}
		updates["rpm_limit"] = *patch.RPMLimit
	}
	if patch.TPMLimit != nil {
		if *patch.TPMLimit < 0 {
			return domain.Tenant{}, fmt.Errorf("%w: tpm_limit must be >= 0", domain.ErrInvalidArgument)
		}
		updates["tpm_limit"] = *patch.TPMLimit
	}
	if patch.IsActive != nil {
		updates["is_active"] = *patch.IsActive
	}

	res := r.db.WithContext(ctx).
		Model(&tenantModel{}).
		Where("id = ?", tenantID).
		Updates(updates)
	if res.Error != nil {
		return domain.Tenant{}, mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.Tenant{}, domain.ErrNotFound
	}
	return r.GetTenant(ctx, tenantID)
}

func (r *TenantRepo) CreateAPIKey(ctx context.Context, k domain.APIKey) (domain.APIKey, error) {
	m := apiKeyModel{
		TenantID:  k.TenantID,
		Name:      k.Name,
		KeyPrefix: k.KeyPrefix,
		KeyHash:   k.KeyHash,
		IsActive:  k.IsActive,
		ExpiresAt: k.ExpiresAt,
	}
	if err := r.db.WithContext(ctx).Create(&m).Error; err != nil {
		return domain.APIKey{}, mapErr(err)
	}
	return m.toDomain(), nil
}

func (r *TenantRepo) ListAPIKeys(ctx context.Context, tenantID string) ([]domain.APIKey, error) {
	var models []apiKeyModel
	q := r.db.WithContext(ctx).Order("id ASC")
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Find(&models).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.APIKey, 0, len(models))
	for _, m := range models {
		out = append(out, m.toDomain())
	}
	return out, nil
}

// SetAPIKeyActive 显式通过 map[string]any 启停 API Key，防止 active=false 被 GORM 静默跳过。
func (r *TenantRepo) SetAPIKeyActive(ctx context.Context, keyID int64, active bool) (domain.APIKey, error) {
	res := r.db.WithContext(ctx).
		Model(&apiKeyModel{}).
		Where("id = ?", keyID).
		Updates(map[string]any{
			"is_active":  active,
			"updated_at": time.Now().UTC(),
		})
	if res.Error != nil {
		return domain.APIKey{}, mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.APIKey{}, domain.ErrNotFound
	}
	var m apiKeyModel
	if err := r.db.WithContext(ctx).Where("id = ?", keyID).Take(&m).Error; err != nil {
		return domain.APIKey{}, mapErr(err)
	}
	return m.toDomain(), nil
}
