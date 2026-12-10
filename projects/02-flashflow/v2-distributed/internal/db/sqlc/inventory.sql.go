package sqlc

import "context"

func (q *Queries) GetInventorySnapshot(ctx context.Context, productID int64) (Inventory, error) {
	row := q.db.QueryRow(ctx, `
SELECT product_id, total_stock, available_stock, reserved_stock, version, updated_at
FROM inventory
WHERE product_id = $1`, productID)
	var i Inventory
	err := row.Scan(&i.ProductID, &i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version, &i.UpdatedAt)
	return i, err
}

type InsertInventoryDeductionParams struct {
	IdempotencyKey string `json:"idempotency_key"`
	OrderNo        string `json:"order_no"`
	ProductID      int64  `json:"product_id"`
	Quantity       int32  `json:"quantity"`
}

func (q *Queries) InsertInventoryDeduction(ctx context.Context, arg InsertInventoryDeductionParams) (int64, error) {
	tag, err := q.db.Exec(ctx, `
INSERT INTO inventory_deductions (idempotency_key, order_no, product_id, quantity, status)
VALUES ($1, $2, $3, $4, 'deducted')
ON CONFLICT (idempotency_key) DO NOTHING`,
		arg.IdempotencyKey, arg.OrderNo, arg.ProductID, arg.Quantity,
	)
	return tag.RowsAffected(), err
}

type DeductInventoryStockParams struct {
	ProductID int64 `json:"product_id"`
	Quantity  int32 `json:"quantity"`
}

func (q *Queries) DeductInventoryStock(ctx context.Context, arg DeductInventoryStockParams) (Inventory, error) {
	row := q.db.QueryRow(ctx, `
UPDATE inventory
SET available_stock = available_stock - $2,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
  AND available_stock >= $2
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at`,
		arg.ProductID, arg.Quantity,
	)
	var i Inventory
	err := row.Scan(&i.ProductID, &i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version, &i.UpdatedAt)
	return i, err
}

func (q *Queries) MarkInventoryDeductionReleased(ctx context.Context, idempotencyKey string) (int64, error) {
	tag, err := q.db.Exec(ctx, `
UPDATE inventory_deductions
SET status = 'released', updated_at = NOW()
WHERE idempotency_key = $1 AND status = 'deducted'`, idempotencyKey)
	return tag.RowsAffected(), err
}

type ReleaseInventoryStockParams struct {
	ProductID int64 `json:"product_id"`
	Quantity  int32 `json:"quantity"`
}

func (q *Queries) ReleaseInventoryStock(ctx context.Context, arg ReleaseInventoryStockParams) (Inventory, error) {
	row := q.db.QueryRow(ctx, `
UPDATE inventory
SET available_stock = LEAST(total_stock, available_stock + $2),
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at`,
		arg.ProductID, arg.Quantity,
	)
	var i Inventory
	err := row.Scan(&i.ProductID, &i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version, &i.UpdatedAt)
	return i, err
}
