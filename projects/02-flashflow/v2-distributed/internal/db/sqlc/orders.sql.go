package sqlc

import "context"

const getOrderByIdempotencyKey = `
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE idempotency_key = $1
`

func (q *Queries) GetOrderByIdempotencyKey(ctx context.Context, idempotencyKey string) (Order, error) {
	row := q.db.QueryRow(ctx, getOrderByIdempotencyKey, idempotencyKey)
	var i Order
	err := row.Scan(&i.ID, &i.OrderNo, &i.UserID, &i.ProductID, &i.Quantity, &i.UnitPriceCents, &i.TotalCents, &i.Status, &i.IdempotencyKey, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const getOrderByID = `
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE id = $1
`

func (q *Queries) GetOrderByID(ctx context.Context, id int64) (Order, error) {
	row := q.db.QueryRow(ctx, getOrderByID, id)
	var i Order
	err := row.Scan(&i.ID, &i.OrderNo, &i.UserID, &i.ProductID, &i.Quantity, &i.UnitPriceCents, &i.TotalCents, &i.Status, &i.IdempotencyKey, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const getOrderByOrderNo = `
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE order_no = $1
`

func (q *Queries) GetOrderByOrderNo(ctx context.Context, orderNo string) (Order, error) {
	row := q.db.QueryRow(ctx, getOrderByOrderNo, orderNo)
	var i Order
	err := row.Scan(&i.ID, &i.OrderNo, &i.UserID, &i.ProductID, &i.Quantity, &i.UnitPriceCents, &i.TotalCents, &i.Status, &i.IdempotencyKey, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const listUserOrdersCursor = `
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE user_id = $1
  AND ($2::bigint = 0 OR id < $2)
ORDER BY id DESC
LIMIT $3
`

type ListUserOrdersCursorParams struct {
	UserID   int64 `json:"user_id"`
	CursorID int64 `json:"cursor_id"`
	Limit    int32 `json:"limit"`
}

func (q *Queries) ListUserOrdersCursor(ctx context.Context, arg ListUserOrdersCursorParams) ([]Order, error) {
	rows, err := q.db.Query(ctx, listUserOrdersCursor, arg.UserID, arg.CursorID, arg.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Order{}
	for rows.Next() {
		var i Order
		if err := rows.Scan(&i.ID, &i.OrderNo, &i.UserID, &i.ProductID, &i.Quantity, &i.UnitPriceCents, &i.TotalCents, &i.Status, &i.IdempotencyKey, &i.CreatedAt, &i.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

const createOrder = `
INSERT INTO orders (
    order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
`

type CreateOrderParams struct {
	OrderNo        string `json:"order_no"`
	UserID         int64  `json:"user_id"`
	ProductID      int64  `json:"product_id"`
	Quantity       int32  `json:"quantity"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	TotalCents     int64  `json:"total_cents"`
	Status         string `json:"status"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (q *Queries) CreateOrder(ctx context.Context, arg CreateOrderParams) (Order, error) {
	row := q.db.QueryRow(ctx, createOrder,
		arg.OrderNo, arg.UserID, arg.ProductID, arg.Quantity,
		arg.UnitPriceCents, arg.TotalCents, arg.Status, arg.IdempotencyKey,
	)
	var i Order
	err := row.Scan(&i.ID, &i.OrderNo, &i.UserID, &i.ProductID, &i.Quantity, &i.UnitPriceCents, &i.TotalCents, &i.Status, &i.IdempotencyKey, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const updateOrderStatus = `
UPDATE orders
SET status = $2,
    updated_at = NOW()
WHERE order_no = $1
  AND status = 'pending_confirm'
`

type UpdateOrderStatusParams struct {
	OrderNo string `json:"order_no"`
	Status  string `json:"status"`
}

func (q *Queries) UpdateOrderStatus(ctx context.Context, arg UpdateOrderStatusParams) (int64, error) {
	tag, err := q.db.Exec(ctx, updateOrderStatus, arg.OrderNo, arg.Status)
	return tag.RowsAffected(), err
}

const getProductV2OrderStats = `
SELECT
    COUNT(*)::bigint AS total_orders,
    COALESCE(SUM(quantity), 0)::bigint AS total_quantity,
    COUNT(*) FILTER (WHERE status = 'confirmed')::bigint AS confirmed_orders,
    COALESCE(SUM(quantity) FILTER (WHERE status = 'confirmed'), 0)::bigint AS confirmed_quantity,
    COUNT(*) FILTER (WHERE status = 'pending_confirm')::bigint AS pending_orders,
    COUNT(*) FILTER (WHERE status IN ('cancelled', 'failed'))::bigint AS failed_orders
FROM orders
WHERE product_id = $1
`

type GetProductV2OrderStatsRow struct {
	TotalOrders       int64 `json:"total_orders"`
	TotalQuantity     int64 `json:"total_quantity"`
	ConfirmedOrders   int64 `json:"confirmed_orders"`
	ConfirmedQuantity int64 `json:"confirmed_quantity"`
	PendingOrders     int64 `json:"pending_orders"`
	FailedOrders      int64 `json:"failed_orders"`
}

func (q *Queries) GetProductV2OrderStats(ctx context.Context, productID int64) (GetProductV2OrderStatsRow, error) {
	row := q.db.QueryRow(ctx, getProductV2OrderStats, productID)
	var i GetProductV2OrderStatsRow
	err := row.Scan(
		&i.TotalOrders, &i.TotalQuantity, &i.ConfirmedOrders,
		&i.ConfirmedQuantity, &i.PendingOrders, &i.FailedOrders,
	)
	return i, err
}
