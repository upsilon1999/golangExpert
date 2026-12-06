package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"example.com/flashflow-v1/internal/db/sqlc"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
	"example.com/flashflow-v1/internal/repository/pg"
)

const (
	maxOrderQuantityPerReq = 5
	maxSimulatedWork       = 2 * time.Second
)

// PlaceSeckillInput 秒杀下单业务入参。
type PlaceSeckillInput struct {
	UserID         int64
	ProductID      int64
	Quantity       int32
	IdempotencyKey string
	Mode           domain.SeckillMode
	// SimulatedWorkMs 仅用于压测实验（需 ALLOW_LAB_MODES=true）：
	// 模拟真实业务中“在数据库事务内执行风控/优惠券/远程 RPC 耗时”的经典长事务反模式。
	SimulatedWorkMs int
}

// SeckillResult 下单结果，标记 IdempotentHit 方便客户端与测试区分首次创建与幂等重放。
type SeckillResult struct {
	Order         domain.Order       `json:"order"`
	Mode          domain.SeckillMode `json:"mode"`
	IdempotentHit bool               `json:"idempotent_hit"`
}

// OrderPage 用户订单游标分页结果。
type OrderPage struct {
	Items      []domain.Order `json:"items"`
	NextCursor int64          `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
}

// OrderService 实现 V1 模块化单体的同步事务秒杀下单与订单查询。
type OrderService struct {
	store           TxRunner
	productCache    ProductCacheStore
	metrics         *metrics.Metrics
	logger          *slog.Logger
	allowLabModes   bool
	defaultTxWork   time.Duration
	queryTimeout    time.Duration
}

// OrderServiceOptions 配置 OrderService 的超时与实验开关。
type OrderServiceOptions struct {
	AllowLabModes bool
	DefaultTxWork time.Duration
	QueryTimeout  time.Duration
}

// NewOrderService 构造订单服务。
func NewOrderService(
	store TxRunner,
	productCache ProductCacheStore,
	m *metrics.Metrics,
	logger *slog.Logger,
	opts OrderServiceOptions,
) *OrderService {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.QueryTimeout <= 0 {
		opts.QueryTimeout = 3 * time.Second
	}
	return &OrderService{
		store:         store,
		productCache:  productCache,
		metrics:       m,
		logger:        logger,
		allowLabModes: opts.AllowLabModes,
		defaultTxWork: opts.DefaultTxWork,
		queryTimeout:  opts.QueryTimeout,
	}
}

// PlaceSeckillOrder 执行 V1 同步事务秒杀下单。
// 支持三种并发控制模式以完成 Stage 2 → Stage 3 演进诊断实验：
//   - pessimistic（默认生产模式）：SELECT ... FOR UPDATE 行锁，强一致 0 超卖，但高并发下会排队打满连接池；
//   - optimistic（对比模式）：version 字段 CAS 乐观锁，0 超卖，但单热点 SKU 冲突率飙升；
//   - unsafe（仅限教学复现）：无锁先读后写，直观复现丢失更新超卖（即使表上有 CHECK >= 0 约束！）。
func (s *OrderService) PlaceSeckillOrder(ctx context.Context, in PlaceSeckillInput) (SeckillResult, error) {
	if in.UserID <= 0 || in.ProductID <= 0 || in.Quantity <= 0 || in.Quantity > maxOrderQuantityPerReq {
		return SeckillResult{}, fmt.Errorf("%w: quantity must be between 1 and %d", domain.ErrInvalidInput, maxOrderQuantityPerReq)
	}

	mode := in.Mode
	if mode == "" {
		mode = domain.SeckillModePessimistic
	}
	if !mode.IsValid() {
		return SeckillResult{}, fmt.Errorf("%w: unsupported seckill mode %q", domain.ErrInvalidInput, mode)
	}
	if mode != domain.SeckillModePessimistic && !s.allowLabModes {
		return SeckillResult{}, domain.ErrLabModeDisabled
	}

	txWork := s.defaultTxWork
	if in.SimulatedWorkMs > 0 {
		if !s.allowLabModes {
			return SeckillResult{}, domain.ErrLabModeDisabled
		}
		txWork = time.Duration(in.SimulatedWorkMs) * time.Millisecond
		if txWork > maxSimulatedWork {
			txWork = maxSimulatedWork
		}
	}

	// 为每次下单绑定硬超时，防止连接池满载时请求无限挂起导致雪崩。
	txCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()

	clientProvidedKey := strings.TrimSpace(in.IdempotencyKey) != ""
	idemKey := strings.TrimSpace(in.IdempotencyKey)
	if idemKey == "" {
		idemKey = "auto-" + uuid.NewString()
	}

	// 1. 幂等快速路径：若客户端显式传入幂等键且该订单已落库，直接复用旧订单，不争抢库存行锁！
	if clientProvidedKey {
		existing, err := s.store.Queries().GetOrderByIdempotencyKey(txCtx, idemKey)
		if err == nil {
			if existing.UserID != in.UserID {
				return SeckillResult{}, domain.ErrForbidden
			}
			s.metrics.RecordSeckill(string(mode), "idempotent_hit")
			return SeckillResult{
				Order:         mapSQLCOrder(existing),
				Mode:          mode,
				IdempotentHit: true,
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			s.recordErrorMetric(mode, err)
			return SeckillResult{}, pg.TranslateError(err)
		}
	}

	// 2. 开启同步数据库事务：锁库存 -> 扣库存 -> 建订单
	var created domain.Order
	err := s.store.InTx(txCtx, func(q sqlc.Querier) error {
		prod, err := q.GetProductWithInventory(txCtx, in.ProductID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrProductNotFound
			}
			return pg.TranslateError(err)
		}

		switch mode {
		case domain.SeckillModePessimistic:
			// [V1 生产默认] 悲观行锁：在事务提交前，同一商品的所有并发下单全部在此行阻塞排队！
			inv, err := q.GetInventoryForUpdate(txCtx, in.ProductID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.ErrProductNotFound
				}
				return pg.TranslateError(err)
			}
			if inv.AvailableStock < in.Quantity {
				return domain.ErrInsufficientStock
			}
			if err := sleepWithContext(txCtx, txWork); err != nil {
				return pg.TranslateError(err)
			}
			if _, err := q.DeductInventoryPessimistic(txCtx, sqlc.DeductInventoryPessimisticParams{
				ProductID: in.ProductID,
				Quantity:  in.Quantity,
			}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.ErrInsufficientStock
				}
				return pg.TranslateError(err)
			}

		case domain.SeckillModeOptimistic:
			// [对比实验] 乐观锁：不锁行，读取 version 快照；更新时用 WHERE version = $3 做 CAS。
			inv, err := q.GetInventorySnapshot(txCtx, in.ProductID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.ErrProductNotFound
				}
				return pg.TranslateError(err)
			}
			if inv.AvailableStock < in.Quantity {
				return domain.ErrInsufficientStock
			}
			if err := sleepWithContext(txCtx, txWork); err != nil {
				return pg.TranslateError(err)
			}
			affected, err := q.DeductInventoryOptimistic(txCtx, sqlc.DeductInventoryOptimisticParams{
				ProductID: in.ProductID,
				Quantity:  in.Quantity,
				Version:   inv.Version,
			})
			if err != nil {
				return pg.TranslateError(err)
			}
			if affected == 0 {
				return domain.ErrConcurrencyConflict
			}

		case domain.SeckillModeUnsafe:
			// [反面教材] 无锁应用层 Read-Modify-Write：
			// 两个并发事务同时读到 available_stock = 50 -> 各自在内存算出 49 -> 各自覆盖写入 49 并创建订单！
			inv, err := q.GetInventorySnapshot(txCtx, in.ProductID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.ErrProductNotFound
				}
				return pg.TranslateError(err)
			}
			if inv.AvailableStock < in.Quantity {
				return domain.ErrInsufficientStock
			}
			// 若未指定外部耗时，注入极短 3ms 并发窗口，让本地高速 SSD 也能稳定复现丢失更新超卖现象
			window := txWork
			if window == 0 {
				window = 3 * time.Millisecond
			}
			if err := sleepWithContext(txCtx, window); err != nil {
				return pg.TranslateError(err)
			}
			newStock := inv.AvailableStock - in.Quantity
			if _, err := q.SetInventoryStockUnsafe(txCtx, sqlc.SetInventoryStockUnsafeParams{
				ProductID:      in.ProductID,
				AvailableStock: newStock,
			}); err != nil {
				return pg.TranslateError(err)
			}
		}

		orderNo := fmt.Sprintf("FF%s-%s", time.Now().Format("20060102150405"), strings.ToUpper(uuid.NewString()[:8]))
		row, err := q.CreateOrder(txCtx, sqlc.CreateOrderParams{
			OrderNo:        orderNo,
			UserID:         in.UserID,
			ProductID:      in.ProductID,
			Quantity:       in.Quantity,
			UnitPriceCents: prod.PriceCents,
			TotalCents:     prod.PriceCents * int64(in.Quantity),
			Status:         "created",
			IdempotencyKey: idemKey,
		})
		if err != nil {
			return err
		}
		created = mapSQLCOrder(row)
		return nil
	})

	if err != nil {
		// 并发幂等兜底：若两个携带相同 X-Idempotency-Key 的请求同时穿透快速路径并触发 DB 唯一键冲突，
		// 安全回查已落库订单并返回，保证严格幂等且绝不重复扣库存！
		if clientProvidedKey && pg.IsUniqueViolation(err) {
			existing, getErr := s.store.Queries().GetOrderByIdempotencyKey(txCtx, idemKey)
			if getErr == nil {
				if existing.UserID != in.UserID {
					return SeckillResult{}, domain.ErrForbidden
				}
				s.metrics.RecordSeckill(string(mode), "idempotent_hit")
				return SeckillResult{
					Order:         mapSQLCOrder(existing),
					Mode:          mode,
					IdempotentHit: true,
				}, nil
			}
		}
		translated := pg.TranslateError(err)
		s.recordErrorMetric(mode, translated)
		return SeckillResult{}, translated
	}

	// 3. 事务已提交，尽力失效商品详情缓存（Cache-Aside 写后删缓存）
	if s.productCache != nil {
		if delErr := s.productCache.Delete(ctx, in.ProductID); delErr != nil {
			s.logger.WarnContext(ctx, "invalidate product cache after order failed", "product_id", in.ProductID, "err", delErr)
		}
	}

	s.metrics.RecordSeckill(string(mode), "success")
	return SeckillResult{
		Order:         created,
		Mode:          mode,
		IdempotentHit: false,
	}, nil
}

// GetOrderByID 查询单个订单详情，并严格校验归属权（防 IDOR 水平越权！）。
// 仅订单本人或 admin 角色可查看，普通用户拿别的 order_id 会被 403 拦截。
func (s *OrderService) GetOrderByID(ctx context.Context, requesterID int64, requesterRole string, orderID int64) (domain.Order, error) {
	if orderID <= 0 {
		return domain.Order{}, fmt.Errorf("%w: invalid order id", domain.ErrInvalidInput)
	}
	row, err := s.store.Queries().GetOrderByID(ctx, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Order{}, domain.ErrOrderNotFound
		}
		return domain.Order{}, pg.TranslateError(err)
	}
	if requesterRole != domain.RoleAdmin && row.UserID != requesterID {
		return domain.Order{}, domain.ErrForbidden
	}
	return mapSQLCOrder(row), nil
}

// ListUserOrdersCursor 使用 (user_id, id DESC) 游标分页查询当前用户的历史订单。
func (s *OrderService) ListUserOrdersCursor(ctx context.Context, userID, cursorID int64, limit int32) (OrderPage, error) {
	if cursorID < 0 {
		return OrderPage{}, fmt.Errorf("%w: cursor must be >= 0", domain.ErrInvalidInput)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	rows, err := s.store.Queries().ListUserOrdersCursor(ctx, sqlc.ListUserOrdersCursorParams{
		UserID:   userID,
		CursorID: cursorID,
		Limit:    limit + 1,
	})
	if err != nil {
		return OrderPage{}, pg.TranslateError(err)
	}

	hasMore := int32(len(rows)) > limit
	if hasMore {
		rows = rows[:limit]
	}

	items := make([]domain.Order, 0, len(rows))
	for _, r := range rows {
		items = append(items, mapSQLCOrder(r))
	}

	var nextCursor int64
	if hasMore && len(items) > 0 {
		nextCursor = items[len(items)-1].ID
	}

	return OrderPage{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (s *OrderService) recordErrorMetric(mode domain.SeckillMode, err error) {
	switch {
	case errors.Is(err, domain.ErrInsufficientStock):
		s.metrics.RecordSeckill(string(mode), "out_of_stock")
	case errors.Is(err, domain.ErrConcurrencyConflict):
		s.metrics.RecordSeckill(string(mode), "conflict")
	case errors.Is(err, domain.ErrDBTimeoutOrPoolFull), errors.Is(err, context.DeadlineExceeded):
		s.metrics.RecordSeckill(string(mode), "timeout_or_pool_full")
	default:
		s.metrics.RecordSeckill(string(mode), "error")
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func mapSQLCOrder(o sqlc.Order) domain.Order {
	return domain.Order{
		ID:             o.ID,
		OrderNo:        o.OrderNo,
		UserID:         o.UserID,
		ProductID:      o.ProductID,
		Quantity:       o.Quantity,
		UnitPriceCents: o.UnitPriceCents,
		TotalCents:     o.TotalCents,
		Status:         o.Status,
		IdempotencyKey: o.IdempotencyKey,
		CreatedAt:      o.CreatedAt,
		UpdatedAt:      o.UpdatedAt,
	}
}
