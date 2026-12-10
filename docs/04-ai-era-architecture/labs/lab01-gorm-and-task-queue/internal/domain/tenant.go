package domain

import (
	"context"
	"errors"
	"time"
)

// 领域哨兵错误：上层 Service / HTTP Handler 只依赖这些错误，
// 绝不允许导入 gorm.io/gorm 或 pgconn 来判断数据库底层错误。
var (
	ErrTenantNotFound   = errors.New("tenant not found")
	ErrDuplicateEmail   = errors.New("tenant email already exists")
	ErrInvalidQuota     = errors.New("quota limit cannot be negative")
	ErrKeyNotFound      = errors.New("api key not found")
	ErrDuplicateKeyHash = errors.New("api key hash already exists")
)

// Tenant 是纯领域实体（Domain Entity）：
// 严格禁止出现任何 gorm:"..." 或 json:"..." 传输/存储层 Tag，
// 确保核心业务规则与数据库表结构演化、HTTP 契约解耦。
type Tenant struct {
	ID         int64
	Name       string
	Email      string
	QuotaLimit int64 // 允许为 0（例如配额清零或冻结账户），刻意用于验证 GORM 零值更新坑
	IsActive   bool  // 允许为 false（例如封禁租户），刻意用于验证 GORM 零值更新坑
	CreatedAt  time.Time
	UpdatedAt  time.Time
	APIKeys    []APIKey
}

// APIKey 是租户名下的 API 密钥纯领域实体。
type APIKey struct {
	ID        int64
	TenantID  int64
	Name      string
	KeyPrefix string
	KeyHash   string
	RPM       int
	IsEnabled bool
	CreatedAt time.Time
}

// TenantFilter 描述后台管理端的动态多条件筛选参数（GORM 强项场景）。
// 指针为 nil 表示“不筛选该条件”，指针指向 0 或 false 表示“精确筛选零值”。
type TenantFilter struct {
	Keyword  string
	IsActive *bool
	MaxQuota *int64
	Limit    int
}

// TenantRepository 定义在消费方/领域层的仓储接口。
// 无论是 GORM 实现、pgx+sqlc 实现，还是单元测试的 MemoryFake，都隐式满足它。
type TenantRepository interface {
	CreateTenantWithKey(ctx context.Context, tenant *Tenant, key *APIKey) error
	GetTenantByID(ctx context.Context, id int64) (*Tenant, error)
	UpdateQuotaAndStatus(ctx context.Context, id int64, quotaLimit int64, isActive bool) error
	ListTenantsWithKeys(ctx context.Context, filter TenantFilter) ([]Tenant, error)
}
