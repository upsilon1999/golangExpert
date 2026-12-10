package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/metrics"
	"example.com/flashflow-v2/internal/repository/pg"
)

type TxRunner interface {
	Queries() sqlc.Querier
	InTx(ctx context.Context, fn func(q sqlc.Querier) error) error
}

type ProductCacheStore interface {
	Get(ctx context.Context, productID int64) (domain.ProductWithStock, cache.LookupStatus, error)
	Set(ctx context.Context, item domain.ProductWithStock) error
	SetNull(ctx context.Context, productID int64) error
	Delete(ctx context.Context, productID int64) error
}

type CreateProductInput struct {
	SKU          string
	Name         string
	Description  string
	PriceCents   int64
	InitialStock int32
	IsFlashSale  bool
}

type ProductPage struct {
	Items      []domain.ProductWithStock `json:"items"`
	NextCursor int64                     `json:"next_cursor"`
	HasMore    bool                      `json:"has_more"`
}

// ProductService 在 V1 Cache-Aside 基础上引入 singleflight.Group，
// 彻底解决热点商品缓存过期瞬间的“并发击穿（Cache Breakdown / Thundering Herd）”。
type ProductService struct {
	store        TxRunner
	cache        ProductCacheStore
	seckillStock cache.SeckillStockStore
	metrics      *metrics.Metrics
	logger       *slog.Logger
	sfGroup      singleflight.Group
}

func NewProductService(store TxRunner, c ProductCacheStore, seckillStock cache.SeckillStockStore, m *metrics.Metrics, logger *slog.Logger) *ProductService {
	if logger == nil {
		logger = slog.Default()
	}
	return &ProductService{
		store:        store,
		cache:        c,
		seckillStock: seckillStock,
		metrics:      m,
		logger:       logger,
	}
}

// GetByID 使用 Cache-Aside + Null Cache + singleflight 读取热点商品：
// 当 60 个并发请求同时遭遇 Cache Miss 时，singleflight 保证同一毫秒仅放行 1 个请求回源 PG，
// 其余 59 个请求直接共享结果，彻底根治 V1 实验 A 中的首波回源击穿！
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

	key := fmt.Sprintf("product:%d", productID)
	val, err, shared := s.sfGroup.Do(key, func() (any, error) {
		// 使用脱离单请求取消信号的短超时上下文，防止第一个请求取消导致所有共享协程一起失败
		row, dbErr := s.store.Queries().GetProductWithInventory(context.WithoutCancel(ctx), productID)
		if dbErr != nil {
			if errors.Is(dbErr, pgx.ErrNoRows) {
				if s.cache != nil {
					_ = s.cache.SetNull(context.WithoutCancel(ctx), productID)
				}
				return domain.ProductWithStock{}, domain.ErrProductNotFound
			}
			return domain.ProductWithStock{}, pg.TranslateError(dbErr)
		}

		item := mapProductWithInventory(row)
		if s.cache != nil {
			if setErr := s.cache.Set(context.WithoutCancel(ctx), item); setErr != nil {
				s.logger.Warn("redis product cache set failed", "product_id", productID, "err", setErr)
			}
		}
		return item, nil
	})
	if shared {
		s.metrics.IncSingleflightShared()
	}
	if err != nil {
		return domain.ProductWithStock{}, err
	}
	return val.(domain.ProductWithStock), nil
}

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

	return ProductPage{Items: items, NextCursor: nextCursor, HasMore: hasMore}, nil
}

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

	if s.seckillStock != nil {
		_ = s.seckillStock.ResetStock(ctx, result.ID, result.AvailableStock)
	}
	return result, nil
}

// ResetStock 管理员重置商品库存（同时同步预热 Redis 秒杀库存并清理历史 V2 流水表），供压测实验一键清零。
func (s *ProductService) ResetStock(ctx context.Context, productID int64, stock int32, clearOrders bool) (domain.ProductWithStock, error) {
	if productID <= 0 || stock < 0 {
		return domain.ProductWithStock{}, fmt.Errorf("%w: invalid product_id or stock", domain.ErrInvalidInput)
	}

	partitionKey := strconv.FormatInt(productID, 10)
	err := s.store.InTx(ctx, func(q sqlc.Querier) error {
		if clearOrders {
			if err := q.DeleteInventoryDeductionsByProduct(ctx, productID); err != nil {
				return pg.TranslateError(err)
			}
			if err := q.DeleteConsumedByProduct(ctx, productID); err != nil {
				return pg.TranslateError(err)
			}
			if err := q.DeleteOutboxByProduct(ctx, partitionKey); err != nil {
				return pg.TranslateError(err)
			}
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
	if s.seckillStock != nil {
		if err := s.seckillStock.ResetStock(ctx, productID, stock); err != nil {
			return domain.ProductWithStock{}, fmt.Errorf("sync redis seckill stock: %w", err)
		}
	}

	// 严格遵循 Cache-Aside 写后失效原则：直接返回数据库最新快照，不在此处主动回填读缓存，
	// 让后续首波并发读通过 singleflight 安全回源加载。
	row, err := s.store.Queries().GetProductWithInventory(ctx, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProductWithStock{}, domain.ErrProductNotFound
		}
		return domain.ProductWithStock{}, pg.TranslateError(err)
	}
	return mapProductWithInventory(row), nil
}

// GetV2Stats 返回全链路四层最终一致性对账快照（PG 库存 + Redis 库存 + 订单状态 + Outbox 状态 + Consumer 消费数）。
func (s *ProductService) GetV2Stats(ctx context.Context, productID int64) (domain.ProductV2Stats, error) {
	if productID <= 0 {
		return domain.ProductV2Stats{}, fmt.Errorf("%w: invalid product_id", domain.ErrInvalidInput)
	}
	prod, err := s.store.Queries().GetProductWithInventory(ctx, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProductV2Stats{}, domain.ErrProductNotFound
		}
		return domain.ProductV2Stats{}, pg.TranslateError(err)
	}

	orderStats, err := s.store.Queries().GetProductV2OrderStats(ctx, productID)
	if err != nil {
		return domain.ProductV2Stats{}, pg.TranslateError(err)
	}

	outboxStats, err := s.store.Queries().GetOutboxStatsByProduct(ctx, strconv.FormatInt(productID, 10))
	if err != nil {
		return domain.ProductV2Stats{}, pg.TranslateError(err)
	}

	consumedCount, err := s.store.Queries().CountConsumedEventsByProduct(ctx, productID)
	if err != nil {
		return domain.ProductV2Stats{}, pg.TranslateError(err)
	}

	var redisStock int64 = -1
	if s.seckillStock != nil {
		if val, ok, rErr := s.seckillStock.GetStock(ctx, productID); rErr == nil && ok {
			redisStock = val
		}
	}

	oversold := orderStats.TotalQuantity - int64(prod.TotalStock)
	if oversold < 0 {
		oversold = 0
	}

	// 最终一致性判定黄金标准：
	// 1. 0 超卖，0 待确认订单，0 待发/死信 Outbox；
	// 2. PG 剩余库存 + 已确认订单总件数 == 初始总库存；
	// 3. 若 Redis 已预热，Redis 剩余库存 == PG 剩余库存；
	// 4. 消费者已处理事件数 == 总订单数（0 丢单）。
	isConsistent := oversold == 0 &&
		orderStats.PendingOrders == 0 &&
		outboxStats.PendingCount == 0 &&
		outboxStats.DeadCount == 0 &&
		int64(prod.AvailableStock)+orderStats.ConfirmedQuantity == int64(prod.TotalStock) &&
		consumedCount == orderStats.TotalOrders &&
		(redisStock == -1 || redisStock == int64(prod.AvailableStock))

	return domain.ProductV2Stats{
		ProductID:         productID,
		TotalStock:        prod.TotalStock,
		PGAvailableStock:  prod.AvailableStock,
		RedisStock:        redisStock,
		TotalOrders:       orderStats.TotalOrders,
		TotalQuantity:     orderStats.TotalQuantity,
		ConfirmedOrders:   orderStats.ConfirmedOrders,
		ConfirmedQuantity: orderStats.ConfirmedQuantity,
		PendingOrders:     orderStats.PendingOrders,
		FailedOrders:      orderStats.FailedOrders,
		OutboxPending:     outboxStats.PendingCount,
		OutboxSent:        outboxStats.SentCount,
		OutboxDead:        outboxStats.DeadCount,
		ConsumedEvents:    consumedCount,
		OversoldCount:     oversold,
		IsConsistent:      isConsistent,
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
