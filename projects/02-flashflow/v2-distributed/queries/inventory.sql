-- name: GetInventorySnapshot :one
SELECT product_id, total_stock, available_stock, reserved_stock, version, updated_at
FROM inventory
WHERE product_id = $1;

-- name: InsertInventoryDeduction :execrows
-- 独立库存服务的幂等防重边界：相同 idempotency_key 只允许核销一次。
INSERT INTO inventory_deductions (idempotency_key, order_no, product_id, quantity, status)
VALUES ($1, $2, $3, $4, 'deducted')
ON CONFLICT (idempotency_key) DO NOTHING;

-- name: DeductInventoryStock :one
UPDATE inventory
SET available_stock = available_stock - $2,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
  AND available_stock >= $2
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;

-- name: MarkInventoryDeductionReleased :execrows
UPDATE inventory_deductions
SET status = 'released',
    updated_at = NOW()
WHERE idempotency_key = $1
  AND status = 'deducted';

-- name: ReleaseInventoryStock :one
UPDATE inventory
SET available_stock = LEAST(total_stock, available_stock + $2),
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at;
