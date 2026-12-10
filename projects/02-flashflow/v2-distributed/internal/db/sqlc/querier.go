package sqlc

import (
	"context"
	"time"
)

type Querier interface {
	// Users
	CreateUser(ctx context.Context, arg CreateUserParams) (User, error)
	GetUserByEmail(ctx context.Context, email string) (User, error)
	GetUserByID(ctx context.Context, id int64) (User, error)

	// Products & Admin Reset
	CreateProduct(ctx context.Context, arg CreateProductParams) (Product, error)
	CreateInventory(ctx context.Context, arg CreateInventoryParams) (Inventory, error)
	GetProductBySKU(ctx context.Context, sku string) (Product, error)
	GetProductWithInventory(ctx context.Context, id int64) (GetProductWithInventoryRow, error)
	ListActiveProductsCursor(ctx context.Context, arg ListActiveProductsCursorParams) ([]ListActiveProductsCursorRow, error)
	ResetProductStock(ctx context.Context, arg ResetProductStockParams) (Inventory, error)
	DeleteOrdersByProduct(ctx context.Context, productID int64) error
	DeleteOutboxByProduct(ctx context.Context, partitionKey string) error
	DeleteConsumedByProduct(ctx context.Context, productID int64) error
	DeleteInventoryDeductionsByProduct(ctx context.Context, productID int64) error

	// Orders
	GetOrderByIdempotencyKey(ctx context.Context, idempotencyKey string) (Order, error)
	GetOrderByID(ctx context.Context, id int64) (Order, error)
	GetOrderByOrderNo(ctx context.Context, orderNo string) (Order, error)
	ListUserOrdersCursor(ctx context.Context, arg ListUserOrdersCursorParams) ([]Order, error)
	CreateOrder(ctx context.Context, arg CreateOrderParams) (Order, error)
	UpdateOrderStatus(ctx context.Context, arg UpdateOrderStatusParams) (int64, error)
	GetProductV2OrderStats(ctx context.Context, productID int64) (GetProductV2OrderStatsRow, error)

	// Outbox & Consumer Idempotency
	InsertOutboxEvent(ctx context.Context, arg InsertOutboxEventParams) (OutboxEvent, error)
	ClaimOutboxBatch(ctx context.Context, limit int32) ([]OutboxEvent, error)
	MarkOutboxSent(ctx context.Context, id int64) error
	MarkOutboxRetry(ctx context.Context, arg MarkOutboxRetryParams) error
	MarkOutboxDead(ctx context.Context, arg MarkOutboxDeadParams) error
	GetOutboxStatsByProduct(ctx context.Context, partitionKey string) (GetOutboxStatsByProductRow, error)
	CountAllPendingOutbox(ctx context.Context) (int64, error)
	InsertConsumedEvent(ctx context.Context, arg InsertConsumedEventParams) (int64, error)
	IsEventConsumed(ctx context.Context, eventID string) (bool, error)
	CountConsumedEventsByProduct(ctx context.Context, productID int64) (int64, error)

	// Inventory RPC Service
	GetInventorySnapshot(ctx context.Context, productID int64) (Inventory, error)
	InsertInventoryDeduction(ctx context.Context, arg InsertInventoryDeductionParams) (int64, error)
	DeductInventoryStock(ctx context.Context, arg DeductInventoryStockParams) (Inventory, error)
	MarkInventoryDeductionReleased(ctx context.Context, idempotencyKey string) (int64, error)
	ReleaseInventoryStock(ctx context.Context, arg ReleaseInventoryStockParams) (Inventory, error)
}

var _ Querier = (*Queries)(nil)

type MarkOutboxRetryParams struct {
	ID          int64     `json:"id"`
	LastError   string    `json:"last_error"`
	NextRetryAt time.Time `json:"next_retry_at"`
}

type MarkOutboxDeadParams struct {
	ID        int64  `json:"id"`
	LastError string `json:"last_error"`
}
