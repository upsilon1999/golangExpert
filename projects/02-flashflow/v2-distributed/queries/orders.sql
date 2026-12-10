-- name: GetOrderByIdempotencyKey :one
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE idempotency_key = $1;

-- name: GetOrderByID :one
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE id = $1;

-- name: GetOrderByOrderNo :one
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE order_no = $1;

-- name: ListUserOrdersCursor :many
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE user_id = $1
  AND ($2::bigint = 0 OR id < $2)
ORDER BY id DESC
LIMIT $3;

-- name: CreateOrder :one
INSERT INTO orders (
    order_no,
    user_id,
    product_id,
    quantity,
    unit_price_cents,
    total_cents,
    status,
    idempotency_key
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at;

-- name: UpdateOrderStatus :execrows
UPDATE orders
SET status = $2,
    updated_at = NOW()
WHERE order_no = $1
  AND status = 'pending_confirm';

-- name: GetProductV2OrderStats :one
SELECT
    COUNT(*)::bigint AS total_orders,
    COALESCE(SUM(quantity), 0)::bigint AS total_quantity,
    COUNT(*) FILTER (WHERE status = 'confirmed')::bigint AS confirmed_orders,
    COALESCE(SUM(quantity) FILTER (WHERE status = 'confirmed'), 0)::bigint AS confirmed_quantity,
    COUNT(*) FILTER (WHERE status = 'pending_confirm')::bigint AS pending_orders,
    COUNT(*) FILTER (WHERE status IN ('cancelled', 'failed'))::bigint AS failed_orders
FROM orders
WHERE product_id = $1;
