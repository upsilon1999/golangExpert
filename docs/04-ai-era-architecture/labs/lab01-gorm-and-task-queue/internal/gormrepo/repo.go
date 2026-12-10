package gormrepo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 编译期接口合规性校验：确保 Repo 严格满足领域层接口。
var _ domain.TenantRepository = (*Repo)(nil)

// OpenDB 初始化生产级 GORM PostgreSQL 实例：
// 1. 底层复用 pgx/v5 驱动（gorm.io/driver/postgres 默认底层即 jackc/pgx/v5）；
// 2. SkipDefaultTransaction: true —— 禁用 GORM 为单条写语句偷偷套隐式事务，写吞吐提升 ~30%；
// 3. 显式调优底层 *sql.DB 连接池（MaxOpenConns / MaxIdleConns / ConnMaxLifetime），绝不裸奔默认值！
func OpenDB(ctx context.Context, dsn string, customLogger logger.Interface) (*gorm.DB, error) {
	if customLogger == nil {
		customLogger = logger.Default.LogMode(logger.Warn)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		SkipDefaultTransaction: true,
		PrepareStmt:            false, // 若前置有 PgBouncer 事务级池化必须为 false；直连 PG 热点读可按需评估 true
		Logger:                 customLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("open gorm postgres: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("unwrap sql.DB from gorm: %w", err)
	}
	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping postgres via gorm: %w", err)
	}
	return db, nil
}

// InitLabSchema 用显式 SQL 初始化实验表结构（生产对应 golang-migrate 的 .up.sql）。
// 刻意不使用 db.AutoMigrate(...)，并在 email / key_hash 上建立 PostgreSQL 部分唯一索引
// （WHERE deleted_at IS NULL），从根本上解决 GORM 软删除后的唯一约束冲突坑！
func InitLabSchema(ctx context.Context, db *gorm.DB) error {
	ddl := []string{
		`DROP TABLE IF EXISTS lab_gorm_api_keys;`,
		`DROP TABLE IF EXISTS lab_gorm_tenants;`,
		`CREATE TABLE lab_gorm_tenants (
			id          BIGSERIAL PRIMARY KEY,
			name        VARCHAR(120) NOT NULL,
			email       VARCHAR(180) NOT NULL,
			quota_limit BIGINT       NOT NULL DEFAULT 0 CHECK (quota_limit >= 0),
			is_active   BOOLEAN      NOT NULL DEFAULT TRUE,
			created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
			updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
			deleted_at  TIMESTAMPTZ
		);`,
		// 关键生产技巧：部分唯一索引（Partial Unique Index）。
		// 软删除旧租户后（deleted_at IS NOT NULL），同邮箱重新注册不会触发 23505 唯一冲突！
		`CREATE UNIQUE INDEX uq_lab_gorm_tenants_email_active
			ON lab_gorm_tenants (email)
			WHERE deleted_at IS NULL;`,
		`CREATE INDEX idx_lab_gorm_tenants_deleted_at ON lab_gorm_tenants (deleted_at);`,
		`CREATE TABLE lab_gorm_api_keys (
			id          BIGSERIAL PRIMARY KEY,
			tenant_id   BIGINT       NOT NULL REFERENCES lab_gorm_tenants(id) ON DELETE CASCADE,
			name        VARCHAR(120) NOT NULL,
			key_prefix  VARCHAR(24)  NOT NULL,
			key_hash    VARCHAR(128) NOT NULL,
			rpm         INTEGER      NOT NULL DEFAULT 60,
			is_enabled  BOOLEAN      NOT NULL DEFAULT TRUE,
			created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
			deleted_at  TIMESTAMPTZ
		);`,
		`CREATE INDEX idx_lab_gorm_api_keys_tenant_id ON lab_gorm_api_keys (tenant_id);`,
		`CREATE UNIQUE INDEX uq_lab_gorm_api_keys_hash_active
			ON lab_gorm_api_keys (key_hash)
			WHERE deleted_at IS NULL;`,
	}
	for _, stmt := range ddl {
		if err := db.WithContext(ctx).Exec(stmt).Error; err != nil {
			return fmt.Errorf("exec ddl: %w", err)
		}
	}
	return nil
}

// TranslateError 将 GORM / PostgreSQL 底层错误统一翻译为纯净的领域错误。
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrTenantNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// SQLSTATE 23505: unique_violation
		if pgErr.Code == "23505" {
			if strings.Contains(pgErr.ConstraintName, "email") {
				return domain.ErrDuplicateEmail
			}
			if strings.Contains(pgErr.ConstraintName, "hash") {
				return domain.ErrDuplicateKeyHash
			}
		}
		// SQLSTATE 23514: check_violation
		if pgErr.Code == "23514" {
			return domain.ErrInvalidQuota
		}
	}
	return err
}

// Repo 封装所有 GORM 访问细节，对外只收发纯 domain 实体。
type Repo struct {
	db *gorm.DB
}

func NewRepo(db *gorm.DB) *Repo {
	return &Repo{db: db}
}

// CreateTenantWithKey 在单个显式事务中原子创建租户与初始 API Key。
// ✅ 正确示范：事务内所有操作都使用回调参数 tx，并且通过 WithContext(ctx) 透传取消信号。
func (r *Repo) CreateTenantWithKey(ctx context.Context, tenant *domain.Tenant, key *domain.APIKey) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tm := fromDomainTenant(tenant)
		if err := tx.Create(&tm).Error; err != nil {
			return TranslateError(err)
		}
		tenant.ID = tm.ID
		tenant.CreatedAt = tm.CreatedAt
		tenant.UpdatedAt = tm.UpdatedAt

		if key != nil {
			km := fromDomainAPIKey(key)
			km.TenantID = tm.ID
			if err := tx.Create(&km).Error; err != nil {
				return TranslateError(err)
			}
			key.ID = km.ID
			key.TenantID = tm.ID
			key.CreatedAt = km.CreatedAt
		}
		return nil
	})
}

// GetTenantByID 查询单个租户。
// ✅ 正确示范：用 Take(&m) 替代 First(&m)（避免无意义的 ORDER BY id），并翻译 ErrRecordNotFound。
func (r *Repo) GetTenantByID(ctx context.Context, id int64) (*domain.Tenant, error) {
	var m tenantModel
	err := r.db.WithContext(ctx).Where("id = ?", id).Take(&m).Error
	if err != nil {
		return nil, TranslateError(err)
	}
	d := toDomainTenant(m)
	return &d, nil
}

// SoftDeleteTenant 软删除租户（设置 deleted_at = NOW()）。
func (r *Repo) SoftDeleteTenant(ctx context.Context, id int64) error {
	res := r.db.WithContext(ctx).Delete(&tenantModel{}, id)
	if res.Error != nil {
		return TranslateError(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.ErrTenantNotFound
	}
	return nil
}

// UpdateQuotaAndStatus 生产级更新租户配额和启用状态（即使传入 0 和 false 也能正确写入！）。
// ✅ 正确示范：使用 map[string]any（或 Select 显式白名单）并检查 RowsAffected == 0。
func (r *Repo) UpdateQuotaAndStatus(ctx context.Context, id int64, quotaLimit int64, isActive bool) error {
	if quotaLimit < 0 {
		return domain.ErrInvalidQuota
	}
	res := r.db.WithContext(ctx).
		Model(&tenantModel{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"quota_limit": quotaLimit,
			"is_active":   isActive,
			"updated_at":  time.Now(),
		})
	if res.Error != nil {
		return TranslateError(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.ErrTenantNotFound
	}
	return nil
}

// ListTenantsWithKeys 展示 GORM 最擅长的“动态多条件组合筛选 + 显式 Preload 消除 N+1”。
// ✅ 正确示范：每个查询从 r.db.WithContext(ctx) 派生全新会话，杜绝共享链污染，
// 并仅发 2 条 SQL（1 条查 tenants + 1 条 WHERE tenant_id IN (...) 批量查 api_keys）。
func (r *Repo) ListTenantsWithKeys(ctx context.Context, filter domain.TenantFilter) ([]domain.Tenant, error) {
	q := r.db.WithContext(ctx).Model(&tenantModel{})
	if filter.Keyword != "" {
		q = q.Where("name ILIKE ? OR email ILIKE ?", "%"+filter.Keyword+"%", "%"+filter.Keyword+"%")
	}
	if filter.IsActive != nil {
		q = q.Where("is_active = ?", *filter.IsActive)
	}
	if filter.MaxQuota != nil {
		q = q.Where("quota_limit <= ?", *filter.MaxQuota)
	}
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	var models []tenantModel
	err := q.
		Preload("APIKeys", func(db *gorm.DB) *gorm.DB {
			return db.Select("id", "tenant_id", "name", "key_prefix", "key_hash", "rpm", "is_enabled", "created_at").
				Order("id ASC")
		}).
		Order("id ASC").
		Limit(limit).
		Find(&models).Error
	if err != nil {
		return nil, TranslateError(err)
	}

	out := make([]domain.Tenant, 0, len(models))
	for _, m := range models {
		out = append(out, toDomainTenant(m))
	}
	return out, nil
}

// =============================================================================
// 以下 4 个以 Pitfall 开头的方法专门用于教学实验：亲手复现 GORM 高发生产血坑！
// =============================================================================

// Pitfall1_ZeroValueUpdateBug ❌ 坑 1 复现：
// 用 struct 传给 Updates(...)，GORM 会静默忽略所有 Go 零值字段（0 / false / ""）！
// 结果：看似更新成功且 err == nil，但数据库里的 quota_limit 和 is_active 纹丝未动！
func (r *Repo) Pitfall1_ZeroValueUpdateBug(ctx context.Context, id int64, quotaLimit int64, isActive bool) error {
	return r.db.WithContext(ctx).
		Model(&tenantModel{}).
		Where("id = ?", id).
		Updates(tenantModel{
			QuotaLimit: quotaLimit, // 当传入 0 时，GORM 直接跳过不生成 SET quota_limit = 0！
			IsActive:   isActive,   // 当传入 false 时，GORM 直接跳过不生成 SET is_active = false！
		}).Error
}

// Pitfall2_NPlusOneBug ❌ 坑 2 复现：
// 先查出 N 个租户（1 条 SQL），再在 for 循环里逐个查每个租户的 API Keys（N 条 SQL），
// 总计发送 1 + N 条 SQL！当 N=20 时发 21 条，N=500 时直接打爆数据库！
func (r *Repo) Pitfall2_NPlusOneBug(ctx context.Context, limit int) ([]domain.Tenant, error) {
	var models []tenantModel
	if err := r.db.WithContext(ctx).Order("id ASC").Limit(limit).Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]domain.Tenant, 0, len(models))
	for i := range models {
		var keys []apiKeyModel
		if err := r.db.WithContext(ctx).Where("tenant_id = ?", models[i].ID).Find(&keys).Error; err != nil {
			return nil, err
		}
		models[i].APIKeys = keys
		out = append(out, toDomainTenant(models[i]))
	}
	return out, nil
}

// Pitfall3_TxEscapeBug ❌ 坑 3 复现：
// 在 Transaction(func(tx *gorm.DB)) 回调里，误用了外层的 r.db 而不是回调参数 tx！
// 结果：即使事务后面返回错误触发 ROLLBACK，用 r.db 写入的那条租户记录早已独立提交，造成致命脏数据！
func (r *Repo) Pitfall3_TxEscapeBug(ctx context.Context, tenant *domain.Tenant) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tm := fromDomainTenant(tenant)
		// ❌ 致命失误：写成了 r.db.WithContext(ctx).Create(&tm) 而不是 tx.Create(&tm)！
		if err := r.db.WithContext(ctx).Create(&tm).Error; err != nil {
			return TranslateError(err)
		}
		tenant.ID = tm.ID
		// 模拟第二步创建 Key 失败，理应把刚刚创建的租户一并回滚
		return errors.New("simulated downstream failure: rollback expected")
	})
}

// Pitfall4_FindSilentNotFoundBug ❌ 坑 4 复现：
// 对查不存在的主键误用 Find(&m) 而不是 Take(&m)/First(&m)：
// Find 查不到记录时 err 依然是 nil，返回零值结构体（ID == 0），极易引发后续越权或空对象逻辑炸弹！
func (r *Repo) Pitfall4_FindSilentNotFoundBug(ctx context.Context, nonExistentID int64) (*domain.Tenant, error) {
	var m tenantModel
	err := r.db.WithContext(ctx).Where("id = ?", nonExistentID).Find(&m).Error
	if err != nil {
		return nil, err
	}
	d := toDomainTenant(m)
	return &d, nil
}
