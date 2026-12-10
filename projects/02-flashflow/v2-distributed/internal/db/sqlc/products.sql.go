package sqlc

import (
	"context"
	"time"
)

const createProduct = `
INSERT INTO products (sku, name, description, price_cents, is_flash_sale, status)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, sku, name, description, price_cents, is_flash_sale, status, created_at, updated_at
`

type CreateProductParams struct {
	Sku         string `json:"sku"`
	Name        string `json:"name"`
	Description string `json:"description"`
	PriceCents  int64  `json:"price_cents"`
	IsFlashSale bool   `json:"is_flash_sale"`
	Status      string `json:"status"`
}

func (q *Queries) CreateProduct(ctx context.Context, arg CreateProductParams) (Product, error) {
	row := q.db.QueryRow(ctx, createProduct, arg.Sku, arg.Name, arg.Description, arg.PriceCents, arg.IsFlashSale, arg.Status)
	var i Product
	err := row.Scan(&i.ID, &i.Sku, &i.Name, &i.Description, &i.PriceCents, &i.IsFlashSale, &i.Status, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const createInventory = `
INSERT INTO inventory (product_id, total_stock, available_stock, reserved_stock, version)
VALUES ($1, $2, $3, 0, 1)
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at
`

type CreateInventoryParams struct {
	ProductID      int64 `json:"product_id"`
	TotalStock     int32 `json:"total_stock"`
	AvailableStock int32 `json:"available_stock"`
}

func (q *Queries) CreateInventory(ctx context.Context, arg CreateInventoryParams) (Inventory, error) {
	row := q.db.QueryRow(ctx, createInventory, arg.ProductID, arg.TotalStock, arg.AvailableStock)
	var i Inventory
	err := row.Scan(&i.ProductID, &i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version, &i.UpdatedAt)
	return i, err
}

const getProductBySKU = `
SELECT id, sku, name, description, price_cents, is_flash_sale, status, created_at, updated_at
FROM products
WHERE sku = $1
`

func (q *Queries) GetProductBySKU(ctx context.Context, sku string) (Product, error) {
	row := q.db.QueryRow(ctx, getProductBySKU, sku)
	var i Product
	err := row.Scan(&i.ID, &i.Sku, &i.Name, &i.Description, &i.PriceCents, &i.IsFlashSale, &i.Status, &i.CreatedAt, &i.UpdatedAt)
	return i, err
}

const getProductWithInventory = `
SELECT
    p.id, p.sku, p.name, p.description, p.price_cents, p.is_flash_sale, p.status, p.created_at, p.updated_at,
    i.total_stock, i.available_stock, i.reserved_stock, i.version
FROM products p
JOIN inventory i ON i.product_id = p.id
WHERE p.id = $1
`

type GetProductWithInventoryRow struct {
	ID             int64     `json:"id"`
	Sku            string    `json:"sku"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	PriceCents     int64     `json:"price_cents"`
	IsFlashSale    bool      `json:"is_flash_sale"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	TotalStock     int32     `json:"total_stock"`
	AvailableStock int32     `json:"available_stock"`
	ReservedStock  int32     `json:"reserved_stock"`
	Version        int64     `json:"version"`
}

func (q *Queries) GetProductWithInventory(ctx context.Context, id int64) (GetProductWithInventoryRow, error) {
	row := q.db.QueryRow(ctx, getProductWithInventory, id)
	var i GetProductWithInventoryRow
	err := row.Scan(
		&i.ID, &i.Sku, &i.Name, &i.Description, &i.PriceCents, &i.IsFlashSale, &i.Status, &i.CreatedAt, &i.UpdatedAt,
		&i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version,
	)
	return i, err
}

const listActiveProductsCursor = `
SELECT
    p.id, p.sku, p.name, p.description, p.price_cents, p.is_flash_sale, p.status, p.created_at, p.updated_at,
    i.total_stock, i.available_stock, i.reserved_stock, i.version
FROM products p
JOIN inventory i ON i.product_id = p.id
WHERE p.status = 'active'
  AND ($1::bigint = 0 OR p.id < $1)
ORDER BY p.id DESC
LIMIT $2
`

type ListActiveProductsCursorParams struct {
	CursorID int64 `json:"cursor_id"`
	Limit    int32 `json:"limit"`
}

type ListActiveProductsCursorRow struct {
	ID             int64     `json:"id"`
	Sku            string    `json:"sku"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	PriceCents     int64     `json:"price_cents"`
	IsFlashSale    bool      `json:"is_flash_sale"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	TotalStock     int32     `json:"total_stock"`
	AvailableStock int32     `json:"available_stock"`
	ReservedStock  int32     `json:"reserved_stock"`
	Version        int64     `json:"version"`
}

func (q *Queries) ListActiveProductsCursor(ctx context.Context, arg ListActiveProductsCursorParams) ([]ListActiveProductsCursorRow, error) {
	rows, err := q.db.Query(ctx, listActiveProductsCursor, arg.CursorID, arg.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ListActiveProductsCursorRow{}
	for rows.Next() {
		var i ListActiveProductsCursorRow
		if err := rows.Scan(
			&i.ID, &i.Sku, &i.Name, &i.Description, &i.PriceCents, &i.IsFlashSale, &i.Status, &i.CreatedAt, &i.UpdatedAt,
			&i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version,
		); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

const resetProductStock = `
UPDATE inventory
SET total_stock = $2,
    available_stock = $2,
    reserved_stock = 0,
    version = version + 1,
    updated_at = NOW()
WHERE product_id = $1
RETURNING product_id, total_stock, available_stock, reserved_stock, version, updated_at
`

type ResetProductStockParams struct {
	ProductID int64 `json:"product_id"`
	Stock     int32 `json:"stock"`
}

func (q *Queries) ResetProductStock(ctx context.Context, arg ResetProductStockParams) (Inventory, error) {
	row := q.db.QueryRow(ctx, resetProductStock, arg.ProductID, arg.Stock)
	var i Inventory
	err := row.Scan(&i.ProductID, &i.TotalStock, &i.AvailableStock, &i.ReservedStock, &i.Version, &i.UpdatedAt)
	return i, err
}

func (q *Queries) DeleteOrdersByProduct(ctx context.Context, productID int64) error {
	_, err := q.db.Exec(ctx, `DELETE FROM orders WHERE product_id = $1`, productID)
	return err
}

func (q *Queries) DeleteOutboxByProduct(ctx context.Context, partitionKey string) error {
	_, err := q.db.Exec(ctx, `DELETE FROM outbox_events WHERE aggregate_type = 'order' AND partition_key = $1`, partitionKey)
	return err
}

func (q *Queries) DeleteConsumedByProduct(ctx context.Context, productID int64) error {
	_, err := q.db.Exec(ctx, `DELETE FROM consumed_events WHERE product_id = $1`, productID)
	return err
}

func (q *Queries) DeleteInventoryDeductionsByProduct(ctx context.Context, productID int64) error {
	_, err := q.db.Exec(ctx, `DELETE FROM inventory_deductions WHERE product_id = $1`, productID)
	return err
}
