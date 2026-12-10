package domain

import "time"

const (
	RoleUser  = "user"
	RoleAdmin = "admin"
)

// V2 异步订单状态机：
// pending_confirm -> confirmed（Consumer 调用 Inventory gRPC 核销成功）
// pending_confirm -> cancelled（库存不足/业务拒绝）
// pending_confirm -> failed（死信/不可恢复故障）
const (
	OrderStatusPendingConfirm = "pending_confirm"
	OrderStatusConfirmed      = "confirmed"
	OrderStatusCancelled      = "cancelled"
	OrderStatusFailed         = "failed"
)

const (
	OutboxStatusPending    = "PENDING"
	OutboxStatusProcessing = "PROCESSING"
	OutboxStatusSent       = "SENT"
	OutboxStatusDead       = "DEAD"
)

// User 纯领域用户模型。
type User struct {
	ID           int64     `json:"id"`
	Email        string    `json:"email"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ProductWithStock 商品与库存视图。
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

// Order V2 订单领域实体。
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

// ProductV2Stats V2 全链路最终一致性对账快照（覆盖 PG、Redis、Outbox、Consumer 四层状态）。
type ProductV2Stats struct {
	ProductID          int64 `json:"product_id"`
	TotalStock         int32 `json:"total_stock"`
	PGAvailableStock   int32 `json:"pg_available_stock"`
	RedisStock         int64 `json:"redis_stock"`
	TotalOrders        int64 `json:"total_orders"`
	TotalQuantity      int64 `json:"total_quantity"`
	ConfirmedOrders    int64 `json:"confirmed_orders"`
	ConfirmedQuantity  int64 `json:"confirmed_quantity"`
	PendingOrders      int64 `json:"pending_orders"`
	FailedOrders       int64 `json:"failed_orders"`
	OutboxPending      int64 `json:"outbox_pending"`
	OutboxSent         int64 `json:"outbox_sent"`
	OutboxDead         int64 `json:"outbox_dead"`
	ConsumedEvents     int64 `json:"consumed_events"`
	OversoldCount      int64 `json:"oversold_count"`
	IsConsistent       bool  `json:"is_consistent"`
}
