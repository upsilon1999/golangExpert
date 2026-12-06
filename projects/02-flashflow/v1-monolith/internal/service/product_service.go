package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v1/internal/cache"
	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
	"example.com/flashflow-v1/internal/repository/pg"
)

// TxRunner 抽象事务执行能力，使 Service 层既能运行在真实 pgx 事务上，也能在单测中零 DB Fake。
type TxRunner interface {
	Queries() sqlc.Querier
	InTx(ctx context.Context, fn func(q sqlc.Querier) error) error
}

// ProductCacheStore 定义商品缓存最小接口。
type ProductCacheStore interface {
	Get(ctx context.Context, productID int64) (domain.ProductWithStock, cache.LookupStatus, error)
	Set(ctx context.Context, item domain.ProductWithStock) error
	SetNull(ctx context.Context, productID int64) error
	Delete(ctx context.Context, productID int64) error
}

// CreateProductInput 管理员创建秒杀商品入参。
type CreateProductInput struct {
	SKU         string
	Name        string
	Description string
	PriceCents  int64
	InitialStock int32
	IsFlashSale bool
}

// ProductPage 游标分页（Keyset Pagination）响应结构。
type ProductPage struct {
	Items      []domain.ProductWithStock `json:"items"`
	NextCursor int64                     `json:"next_cursor"`
	HasMore    bool                      `json:"has_more"`
}

// ProductService 负责商品查询（Redis Cache-Aside + 防穿透）、游标分页与管理员库存重置。
type ProductService struct {
	store   TxRunner
	cache   ProductCacheStore
	metrics *metrics.Metrics
	logger  *slog.Logger
}

// NewProductService 构造商品服务。
func NewProductService(store TxRunner, c ProductCacheStore, m *metrics.Metrics, logger *slog.Logger) *ProductService {
	if logger == nil {
		logger = slog.Default()
	}
	return &ProductService{
		store:   store,
		cache:   c,
		metrics: m,
		logger:  logger,
	}
}

// GetByID 使用 Cache-Aside 模式读取商品详情与库存：
// 1. 先查 Redis：命中直接返回；命中空值标记（Null Cache）直接返回 404 拦截缓存穿透；
// 2. Redis 异常时记录告警并降级直查 PostgreSQL（不因缓存抖动拖垮主站）；
// 3. 回源查库后异步/尽力写回缓存（查无此物则写短 TTL 空值）。
func (s *ProductService) GetByID(ctx context.Context, productID int64) (domain.ProductWithStock, error) {
	if productID <= 0 {
		return domain.ProductWithStock{}, fmt.Errorf("%w: product id must be positive", domain.ErrInvalidInput)
	}

	if s.cache != nil {
		cached, status, err := s.cache.Get(ctx, productID)
		if err != nil {
			s.metrics.RecordCache("error")
			s.logger.WarnContext(ctx, "redis product cache degraded to db", "product_id", productID, "err", err)
		} else {
			switch status {
			case cache.LookupHit:
				s.metrics.RecordCache("hit")
				return cached, nil
			case cache.LookupNullHit:
				s.metrics.RecordCache("null_hit")
				return domain.ProductWithStock{}, domain.ErrProductNotFound
			case cache.LookupMiss:
				s.metrics.RecordCache("miss")
			}
		}
	}

	row, err := s.store.Queries().GetProductWithInventory(ctx, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if s.cache != nil {
				_ = s.cache.SetNull(ctx, productID)
			}
			return domain.ProductWithStock{}, domain.ErrProductNotFound
		}
		return domain.ProductWithStock{}, pg.TranslateError(err)
	}

	item := mapProductWithInventory(row)
	if s.cache != nil {
		if err := s.cache.Set(ctx, item); err != nil {
			s.logger.WarnContext(ctx, "redis product cache set failed", "product_id", productID, "err", err)
		}
	}
	return item, nil
}

// ListCursor 基于 id DESC 的游标分页（Keyset Pagination），采用 limit+1 技巧判定 HasMore，彻底消除深分页 OFFSET 慢查询。
func (s *ProductService) ListCursor(ctx context.Context, cursorID int64, limit int32) (ProductPage, error) {
	if cursorID < 0 {
		return ProductPage{}, fmt.Errorf("%w: cursor must be >= 0", domain.ErrInvalidInput)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	rows, err := s.store.Queries().ListActiveProductsCursor(ctx, sqlc.ListActiveProductsCursorParams{
		CursorID: cursorID,
		Limit:    limit + 1,
	})
	if err != nil {
		return ProductPage{}, pg.TranslateError(err)
	}

	hasMore := int32(len(rows)) > limit
	if hasMore {
		rows = rows[:limit]
	}

	items := make([]domain.ProductWithStock, 0, len(rows))
	for _, r := range rows {
		items = append(items, domain.ProductWithStock{
			ID:             r.ID,
			SKU:            r.Sku,
			Name:           r.Name,
			Description:    r.Description,
			PriceCents:     r.PriceCents,
			IsFlashSale:    r.IsFlashSale,
			Status:         r.Status,
			TotalStock:     r.TotalStock,
			AvailableStock: r.AvailableStock,
			ReservedStock:  r.ReservedStock,
			Version:        r.Version,
			CreatedAt:      r.CreatedAt,
			UpdatedAt:      r.UpdatedAt,
		})
	}

	var nextCursor int64
	if hasMore && len(items) > 0 {
		nextCursor = items[len(items)-1].ID
	}

	return ProductPage{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// Create 在单一事务内原子创建商品记录与初始库存记录（仅限 Admin 调用）。
func (s *ProductService) Create(ctx context.Context, in CreateProductInput) (domain.ProductWithStock, error) {
	in.SKU = strings.ToUpper(strings.TrimSpace(in.SKU))
	in.Name = strings.TrimSpace(in.Name)
	if len(in.SKU) < 3 || len(in.Name) < 2 || in.PriceCents <= 0 || in.InitialStock < 0 {
		return domain.ProductWithStock{}, fmt.Errorf("%w: invalid product fields", domain.ErrInvalidInput)
	}

	var result domain.ProductWithStock
	err := s.store.InTx(ctx, func(q sqlc.Querier) error {
		prod, err := q.CreateProduct(ctx, sqlc.CreateProductParams{
			Sku:         in.SKU,
			Name:        in.Name,
			Description: strings.TrimSpace(in.Description),
			PriceCents:  in.PriceCents,
			IsFlashSale: in.IsFlashSale,
			Status:      "active",
		})
		if err != nil {
			if pg.IsUniqueViolation(err) {
				return domain.ErrDuplicateSKU
			}
			return pg.TranslateError(err)
		}

		inv, err := q.CreateInventory(ctx, sqlc.CreateInventoryParams{
			ProductID:      prod.ID,
			TotalStock:     in.InitialStock,
			AvailableStock: in.InitialStock,
		})
		if err != nil {
			return pg.TranslateError(err)
		}

		result = domain.ProductWithStock{
			ID:             prod.ID,
			SKU:            prod.Sku,
			Name:           prod.Name,
			Description:    prod.Description,
			PriceCents:     prod.PriceCents,
			IsFlashSale:    prod.IsFlashSale,
			Status:         prod.Status,
			TotalStock:     inv.TotalStock,
			AvailableStock: inv.AvailableStock,
			ReservedStock:  inv.ReservedStock,
			Version:        inv.Version,
			CreatedAt:      prod.CreatedAt,
			UpdatedAt:      prod.UpdatedAt,
		}
		return nil
	})
	if err != nil {
		return domain.ProductWithStock{}, err
	}
	return result, nil
}

// ResetStock 管理员重置商品库存（可选清理该商品的历史压测订单），并主动失效 Redis 缓存。
func (s *ProductService) ResetStock(ctx context.Context, productID int64, stock int32, clearOrders bool) (domain.ProductWithStock, error) {
	if productID <= 0 || stock < 0 {
		return domain.ProductWithStock{}, fmt.Errorf("%w: invalid product_id or stock", domain.ErrInvalidInput)
	}

	err := s.store.InTx(ctx, func(q sqlc.Querier) error {
		if clearOrders {
			if err := q.DeleteOrdersByProduct(ctx, productID); err != nil {
				return pg.TranslateError(err)
			}
		}
		if _, err := q.ResetProductStock(ctx, sqlc.ResetProductStockParams{
			ProductID: productID,
			Stock:     stock,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrProductNotFound
			}
			return pg.TranslateError(err)
		}
		return nil
	})
	if err != nil {
		return domain.ProductWithStock{}, err
	}

	if s.cache != nil {
		_ = s.cache.Delete(ctx, productID)
	}

	return s.GetByID(ctx, productID)
}

// GetOrderStats 获取某商品的压测对账快照（剩余库存 vs 实际订单总件数 vs 超卖件数）。
func (s *ProductService) GetOrderStats(ctx context.Context, productID int64) (domain.ProductOrderStats, error) {
	if productID <= 0 {
		return domain.ProductOrderStats{}, fmt.Errorf("%w: invalid product_id", domain.ErrInvalidInput)
	}
	prod, err := s.store.Queries().GetProductWithInventory(ctx, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProductOrderStats{}, domain.ErrProductNotFound
		}
		return domain.ProductOrderStats{}, pg.TranslateError(err)
	}
	stats, err := s.store.Queries().GetProductOrderStats(ctx, productID)
	if err != nil {
		return domain.ProductOrderStats{}, pg.TranslateError(err)
	}
	oversold := stats.TotalSold - int64(prod.TotalStock)
	if oversold < 0 {
		oversold = 0
	}
	return domain.ProductOrderStats{
		ProductID:      productID,
		TotalStock:     prod.TotalStock,
		AvailableStock: prod.AvailableStock,
		OrderCount:     stats.OrderCount,
		TotalSold:      stats.TotalSold,
		OversoldCount:  oversold,
	}, nil
}

func mapProductWithInventory(r sqlc.GetProductWithInventoryRow) domain.ProductWithStock {
	return domain.ProductWithStock{
		ID:             r.ID,
		SKU:            r.Sku,
		Name:           r.Name,
		Description:    r.Description,
		PriceCents:     r.PriceCents,
		IsFlashSale:    r.IsFlashSale,
		Status:         r.Status,
		TotalStock:     r.TotalStock,
		AvailableStock: r.AvailableStock,
		ReservedStock:  r.ReservedStock,
		Version:        r.Version,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}
}
