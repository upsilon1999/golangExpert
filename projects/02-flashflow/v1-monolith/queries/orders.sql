-- name: GetOrderByIdempotencyKey :one
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE idempotency_key = $1;

-- name: GetOrderByID :one
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE id = $1;

-- name: ListUserOrdersCursor :many
-- 利用 idx_orders_user_id_id (user_id, id DESC) 实现恒定毫秒级用户订单游标分页
SELECT id, order_no, user_id, product_id, quantity, unit_price_cents, total_cents, status, idempotency_key, created_at, updated_at
FROM orders
WHERE user_id = $1
  AND ($2::bigint = 0 OR id < $2)
ORDER BY id DESC
LIMIT $3;

-- name: GetInventoryForUpdate :one
-- 悲观行锁：在当前事务提交或回滚前锁住该商品库存行，其他并发事务必须排队等待
SELECT product_id, total_stock, available_stock, reserved_stock, version, updated_at
FROM inventory
WHERE product_id = $1
FOR UPDATE;

-- name: GetInventorySnapshot :one
-- 普通快照读（不加行锁）：用于乐观锁读取版本号，以及 unsafe 实验模式复现 Read-Modify-Write 丢失更新
SELECT product_id, total_stock, available_stock, reserved_stock, version, updated_at
FROM inventory
WHERE product_id = $1;

-- name: DeductInventoryPessimistic :one
UPDATE inventory
SET available_stock = available_stock - $2,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
  AND available_stock >= $2
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;

-- name: DeductInventoryOptimistic :execrows
-- 乐观锁 CAS：仅当 version 与读取快照时一致且库存充足才扣减，返回受影响行数 0 表示发生并发冲突
UPDATE inventory
SET available_stock = available_stock - $2,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
  AND version = $3
  AND available_stock >= $2;

-- name: SetInventoryStockUnsafe :one
-- [仅限实验对照] 模拟典型的应用层 Read-Modify-Write 覆盖写反模式：
-- 即使表上有 CHECK (available_stock >= 0)，并发下多个事务同时读到旧值后互相覆盖，仍会严重超卖！
UPDATE inventory
SET available_stock = $2,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;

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

-- name: GetProductOrderStats :one
SELECT
    COUNT(*)::bigint AS order_count,
    COALESCE(SUM(quantity), 0)::bigint AS total_sold
FROM orders
WHERE product_id = $1;
