package domain

import "time"

const (
	RoleUser  = "user"
	RoleAdmin = "admin"
)

// SeckillMode 定义 V1 秒杀下单的并发控制模式。
// - pessimistic（默认生产模式）：SELECT ... FOR UPDATE 行锁，0 超卖，但高并发热点下会暴露连接池打满与 RT 飙升瓶颈。
// - optimistic（实验对比模式）：version CAS 乐观锁，0 超卖，但热点竞争下冲突失败率极高。
// - unsafe（仅限教学对比实验）：先读后写不加锁，直观复现并发丢失更新导致的严重超卖。
type SeckillMode string

const (
	SeckillModePessimistic SeckillMode = "pessimistic"
	SeckillModeOptimistic  SeckillMode = "optimistic"
	SeckillModeUnsafe      SeckillMode = "unsafe"
)

// IsValid 检查秒杀模式是否合法。
func (m SeckillMode) IsValid() bool {
	switch m {
	case SeckillModePessimistic, SeckillModeOptimistic, SeckillModeUnsafe:
		return true
	default:
		return false
	}
}

// User 纯领域用户模型（不包含 password_hash 的 JSON 输出，防止意外泄露哈希）。
type User struct {
	ID           int64     `json:"id"`
	Email        string    `json:"email"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ProductWithStock 商品及其库存视图。
type ProductWithStock struct {
	ID             int64     `json:"id"`
	SKU            string    `json:"sku"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	PriceCents     int64     `json:"price_cents"`
	IsFlashSale    bool      `json:"is_flash_sale"`
	Status         string    `json:"status"`
	TotalStock     int32     `json:"total_stock"`
	AvailableStock int32     `json:"available_stock"`
	ReservedStock  int32     `json:"reserved_stock"`
	Version        int64     `json:"version"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Order 秒杀订单领域实体。
type Order struct {
	ID             int64     `json:"id"`
	OrderNo        string    `json:"order_no"`
	UserID         int64     `json:"user_id"`
	ProductID      int64     `json:"product_id"`
	Quantity       int32     `json:"quantity"`
	UnitPriceCents int64     `json:"unit_price_cents"`
	TotalCents     int64     `json:"total_cents"`
	Status         string    `json:"status"`
	IdempotencyKey string    `json:"idempotency_key"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ProductOrderStats 用于压测后自动对账：对比“初始库存 - 剩余库存”与“真实订单总销量”。
type ProductOrderStats struct {
	ProductID      int64 `json:"product_id"`
	TotalStock     int32 `json:"total_stock"`
	AvailableStock int32 `json:"available_stock"`
	OrderCount     int64 `json:"order_count"`
	TotalSold      int64 `json:"total_sold"`
	OversoldCount  int64 `json:"oversold_count"`
}
