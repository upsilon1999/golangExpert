-- name: CreateProduct :one
INSERT INTO products (sku, name, description, price_cents, is_flash_sale, status)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, sku, name, description, price_cents, is_flash_sale, status, created_at, updated_at;

-- name: CreateInventory :one
INSERT INTO inventory (product_id, total_stock, available_stock, reserved_stock, version)
VALUES ($1, $2, $3, 0, 1)
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;

-- name: GetProductBySKU :one
SELECT id, sku, name, description, price_cents, is_flash_sale, status, created_at, updated_at
FROM products
WHERE sku = $1;

-- name: GetProductWithInventory :one
SELECT
    p.id,
    p.sku,
    p.name,
    p.description,
    p.price_cents,
    p.is_flash_sale,
    p.status,
    p.created_at,
    p.updated_at,
    i.total_stock,
    i.available_stock,
    i.reserved_stock,
    i.version
FROM products p
JOIN inventory i ON i.product_id = p.id
WHERE p.id = $1;

-- name: ListActiveProductsCursor :many
SELECT
    p.id,
    p.sku,
    p.name,
    p.description,
    p.price_cents,
    p.is_flash_sale,
    p.status,
    p.created_at,
    p.updated_at,
    i.total_stock,
    i.available_stock,
    i.reserved_stock,
    i.version
FROM products p
JOIN inventory i ON i.product_id = p.id
WHERE p.status = 'active'
  AND ($1::bigint = 0 OR p.id < $1)
ORDER BY p.id DESC
LIMIT $2;

-- name: ResetProductStock :one
UPDATE inventory
SET total_stock = $2,
    available_stock = $2,
    reserved_stock = 0,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;

-- name: DeleteOrdersByProduct :exec
DELETE FROM orders
WHERE product_id = $1;

-- name: DeleteOutboxByProduct :exec
DELETE FROM outbox_events
WHERE aggregate_type = 'order'
  AND partition_key = $1;

-- name: DeleteConsumedByProduct :exec
DELETE FROM consumed_events
WHERE product_id = $1;

-- name: DeleteInventoryDeductionsByProduct :exec
DELETE FROM inventory_deductions
WHERE product_id = $1;
