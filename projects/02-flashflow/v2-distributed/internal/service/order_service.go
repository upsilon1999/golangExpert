package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"golang.org/x/sync/singleflight"

	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/metrics"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/repository/pg"
	"example.com/flashflow-v2/internal/telemetry"
)

type PlaceSeckillInput struct {
	UserID         int64
	ProductID      int64
	Quantity       int32
	IdempotencyKey string
	// WorkMs 模拟下游履约耗时（与 V1 实验 C2 保持相同入参）：
	// 在 V2 中该耗时被完全转移到异步 Consumer -> Inventory gRPC 链路，绝不阻塞 HTTP 接口！
	WorkMs int32
}

type PlaceSeckillResult struct {
	Order        domain.Order `json:"order"`
	Idempotent   bool         `json:"idempotent"`
	RedisRemains int64        `json:"redis_remaining_stock"`
	TraceID      string       `json:"trace_id"`
}

type OrderPage struct {
	Items      []domain.Order `json:"items"`
	NextCursor int64          `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
}

// ProductPriceReader 仅读取商品单价与基础信息（经由 Cache-Aside + singleflight，避免每次下单查商品表）。
type ProductPriceReader interface {
	GetByID(ctx context.Context, productID int64) (domain.ProductWithStock, error)
}

// OrderService 实现 FlashFlow V2 的高并发异步秒杀受理核心链路：
//  1. 先查商品基础信息（命中 Redis + singleflight，微秒级）；
//  2. 执行 Redis Lua 原子预扣（防超卖 + 幂等防重）；若未预热则用 singleflight SET NX 预热一次；
//  3. 开启极短无行锁 PostgreSQL 事务：同事务 INSERT orders(pending_confirm) + INSERT outbox_events(携带 W3C traceparent)；
//  4. 若 PG 事务失败，执行幂等 Redis Lua 补偿回滚库存（防库存泄漏）；
//  5. 立即返回 202 Accepted，后续由 Outbox Relay -> Redpanda -> Order Consumer -> Inventory gRPC 异步最终核销！
type OrderService struct {
	store             TxRunner
	products          ProductPriceReader
	seckillStock      cache.SeckillStockStore
	orderCreatedTopic string
	metrics           *metrics.Metrics
	logger            *slog.Logger
	warmupGroup       singleflight.Group
}

func NewOrderService(
	store TxRunner,
	products ProductPriceReader,
	seckillStock cache.SeckillStockStore,
	orderCreatedTopic string,
	m *metrics.Metrics,
	logger *slog.Logger,
) *OrderService {
	if orderCreatedTopic == "" {
		orderCreatedTopic = "flashflow.order.created"
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &OrderService{
		store:             store,
		products:          products,
		seckillStock:      seckillStock,
		orderCreatedTopic: orderCreatedTopic,
		metrics:           m,
		logger:            logger,
	}
}

func (s *OrderService) PlaceSeckill(ctx context.Context, in PlaceSeckillInput) (PlaceSeckillResult, error) {
	if in.UserID <= 0 || in.ProductID <= 0 || in.Quantity <= 0 || in.Quantity > 10 {
		return PlaceSeckillResult{}, fmt.Errorf("%w: invalid product_id or quantity (1..10)", domain.ErrInvalidInput)
	}
	if in.WorkMs < 0 {
		in.WorkMs = 0
	}
	if in.WorkMs > 3000 {
		in.WorkMs = 3000
	}

	idempKey := strings.TrimSpace(in.IdempotencyKey)
	hasClientKey := idempKey != ""
	if !hasClientKey {
		idempKey = "auto-" + uuid.NewString()
	}

	tracer := telemetry.Tracer("flashflow-order-api")

	// 1. 显式幂等键快速查询（防同一订单重复提交）
	if hasClientKey {
		existing, err := s.store.Queries().GetOrderByIdempotencyKey(ctx, idempKey)
		if err == nil {
			if existing.UserID != in.UserID {
				return PlaceSeckillResult{}, domain.ErrForbidden
			}
			s.metrics.RecordSeckill("duplicate")
			return PlaceSeckillResult{
				Order:      mapOrder(existing),
				Idempotent: true,
				TraceID:    telemetry.TraceIDFromContext(ctx),
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return PlaceSeckillResult{}, pg.TranslateError(err)
		}
	}

	// 2. 获取商品单价（经由 Redis Cache-Aside + singleflight，高并发下几乎零 DB 压力）
	prod, err := s.products.GetByID(ctx, in.ProductID)
	if err != nil {
		return PlaceSeckillResult{}, err
	}

	// 3. Redis Lua 原子预扣库存（核心高并发防线：将单行竞争前移到单线程内存 Redis！）
	luaCtx, luaSpan := tracer.Start(ctx, "redis.lua.pre_deduct")
	luaSpan.SetAttributes(
		attribute.Int64("product.id", in.ProductID),
		attribute.Int("quantity", int(in.Quantity)),
	)
	preRes, err := s.preDeductWithWarmup(luaCtx, in.ProductID, in.Quantity, idempKey)
	if err != nil {
		luaSpan.RecordError(err)
		luaSpan.SetStatus(otelcodes.Error, err.Error())
		luaSpan.End()
		s.metrics.RecordSeckill("error")
		return PlaceSeckillResult{}, err
	}
	luaSpan.SetAttributes(
		attribute.Int64("redis.lua.code", int64(preRes.Code)),
		attribute.Int64("redis.remaining_stock", preRes.RemainingStock),
	)
	luaSpan.End()

	switch preRes.Code {
	case cache.LuaCodeInsufficientStock:
		s.metrics.RecordSeckill("out_of_stock")
		return PlaceSeckillResult{}, domain.ErrInsufficientStock
	case cache.LuaCodeDuplicate:
		// 并发同一幂等键命中 Redis 防重：回查已有订单返回幂等成功
		existing, qErr := s.store.Queries().GetOrderByIdempotencyKey(ctx, idempKey)
		if qErr == nil {
			s.metrics.RecordSeckill("duplicate")
			return PlaceSeckillResult{
				Order:        mapOrder(existing),
				Idempotent:   true,
				RedisRemains: preRes.RemainingStock,
				TraceID:      telemetry.TraceIDFromContext(ctx),
			}, nil
		}
		s.metrics.RecordSeckill("duplicate")
		return PlaceSeckillResult{}, domain.ErrDuplicateRequest
	case cache.LuaCodeSucceeded:
		// 预扣成功，进入第 4 步落库订单 + Outbox
	default:
		s.metrics.RecordSeckill("error")
		return PlaceSeckillResult{}, fmt.Errorf("unexpected lua pre-deduct code: %d", preRes.Code)
	}

	// 4. PostgreSQL 本地事务：纯 INSERT orders + outbox_events（完全不锁 inventory 行！）
	orderNo := fmt.Sprintf("FF2-%s", strings.ToUpper(strings.ReplaceAll(uuid.NewString()[:12], "-", "")))
	eventID := uuid.NewString()
	totalCents := prod.PriceCents * int64(in.Quantity)

	txCtx, txSpan := tracer.Start(ctx, "pg.tx.create_order_and_outbox")
	txSpan.SetAttributes(
		attribute.String("order.no", orderNo),
		attribute.String("outbox.event_id", eventID),
	)

	eventPayload, err := json.Marshal(mq.OrderCreatedEvent{
		EventID:         eventID,
		OrderNo:         orderNo,
		UserID:          in.UserID,
		ProductID:       in.ProductID,
		Quantity:        in.Quantity,
		UnitPriceCents:  prod.PriceCents,
		TotalCents:      totalCents,
		IdempotencyKey:  idempKey,
		SimulateDelayMs: in.WorkMs,
		OccurredAt:      time.Now().UTC(),
	})
	if err != nil {
		txSpan.RecordError(err)
		txSpan.End()
		s.compensateRedisStock(in.ProductID, idempKey)
		return PlaceSeckillResult{}, fmt.Errorf("marshal order created event: %w", err)
	}

	// 把当前 Span 的 W3C traceparent 持久化进 outbox_events，实现跨异步队列的 Jaeger 全链路追踪！
	traceParent := telemetry.InjectTraceParent(txCtx)

	var createdOrder sqlc.Order
	txErr := s.store.InTx(txCtx, func(q sqlc.Querier) error {
		var createErr error
		createdOrder, createErr = q.CreateOrder(txCtx, sqlc.CreateOrderParams{
			OrderNo:        orderNo,
			UserID:         in.UserID,
			ProductID:      in.ProductID,
			Quantity:       in.Quantity,
			UnitPriceCents: prod.PriceCents,
			TotalCents:     totalCents,
			Status:         domain.OrderStatusPendingConfirm,
			IdempotencyKey: idempKey,
		})
		if createErr != nil {
			return createErr
		}

		_, outboxErr := q.InsertOutboxEvent(txCtx, sqlc.InsertOutboxEventParams{
			EventID:       eventID,
			AggregateType: "order",
			AggregateID:   orderNo,
			Topic:         s.orderCreatedTopic,
			PartitionKey:  strconv.FormatInt(in.ProductID, 10),
			Payload:       eventPayload,
			TraceParent:   traceParent,
		})
		return outboxErr
	})

	if txErr != nil {
		txSpan.RecordError(txErr)
		txSpan.SetStatus(otelcodes.Error, txErr.Error())
		txSpan.End()

		// 关键一致性保障：PG 落库失败时，必须幂等补偿回补 Redis 库存，严防少卖/库存泄漏！
		s.compensateRedisStock(in.ProductID, idempKey)

		if pg.IsUniqueViolation(txErr) && hasClientKey {
			existing, qErr := s.store.Queries().GetOrderByIdempotencyKey(ctx, idempKey)
			if qErr == nil {
				s.metrics.RecordSeckill("duplicate")
				return PlaceSeckillResult{
					Order:        mapOrder(existing),
					Idempotent:   true,
					RedisRemains: preRes.RemainingStock,
					TraceID:      telemetry.TraceIDFromContext(ctx),
				}, nil
			}
		}

		s.metrics.RecordSeckill("error")
		return PlaceSeckillResult{}, pg.TranslateError(txErr)
	}
	txSpan.End()

	s.metrics.RecordSeckill("accepted")
	return PlaceSeckillResult{
		Order:        mapOrder(createdOrder),
		Idempotent:   false,
		RedisRemains: preRes.RemainingStock,
		TraceID:      telemetry.TraceIDFromContext(ctx),
	}, nil
}

// preDeductWithWarmup 执行 Redis Lua 预扣；若首次请求发现 Redis 尚未预热，通过 singleflight + SET NX 安全初始化后再扣一次。
func (s *OrderService) preDeductWithWarmup(ctx context.Context, productID int64, qty int32, idempKey string) (cache.PreDeductResult, error) {
	res, err := s.seckillStock.PreDeduct(ctx, productID, qty, idempKey)
	if err != nil {
		return cache.PreDeductResult{}, err
	}
	if res.Code != cache.LuaCodeNotInitialized {
		return res, nil
	}

	// 并发安全预热：同一商品只放行 1 个协程回源 PG 读取权威库存，并用 SET NX 写入 Redis
	warmKey := fmt.Sprintf("warmup:%d", productID)
	_, warmErr, _ := s.warmupGroup.Do(warmKey, func() (any, error) {
		inv, dbErr := s.store.Queries().GetInventorySnapshot(context.WithoutCancel(ctx), productID)
		if dbErr != nil {
			if errors.Is(dbErr, pgx.ErrNoRows) {
				return nil, domain.ErrProductNotFound
			}
			return nil, pg.TranslateError(dbErr)
		}
		return nil, s.seckillStock.InitStockIfAbsent(context.WithoutCancel(ctx), productID, inv.AvailableStock)
	})
	if warmErr != nil {
		return cache.PreDeductResult{}, warmErr
	}

	return s.seckillStock.PreDeduct(ctx, productID, qty, idempKey)
}

func (s *OrderService) compensateRedisStock(productID int64, idempKey string) {
	rbCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.seckillStock.Rollback(rbCtx, productID, idempKey); err != nil {
		s.logger.Error("CRITICAL: failed to rollback redis pre-deducted stock after pg tx failure",
			"product_id", productID, "idempotency_key", idempKey, "err", err)
	}
}

func (s *OrderService) GetByID(ctx context.Context, userID int64, role string, orderID int64) (domain.Order, error) {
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
	if row.UserID != userID && role != domain.RoleAdmin {
		return domain.Order{}, domain.ErrForbidden
	}
	return mapOrder(row), nil
}

func (s *OrderService) ListMyOrders(ctx context.Context, userID, cursorID int64, limit int32) (OrderPage, error) {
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
		items = append(items, mapOrder(r))
	}
	var nextCursor int64
	if hasMore && len(items) > 0 {
		nextCursor = items[len(items)-1].ID
	}
	return OrderPage{Items: items, NextCursor: nextCursor, HasMore: hasMore}, nil
}

func mapOrder(r sqlc.Order) domain.Order {
	return domain.Order{
		ID:             r.ID,
		OrderNo:        r.OrderNo,
		UserID:         r.UserID,
		ProductID:      r.ProductID,
		Quantity:       r.Quantity,
		UnitPriceCents: r.UnitPriceCents,
		TotalCents:     r.TotalCents,
		Status:         r.Status,
		IdempotencyKey: r.IdempotencyKey,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}
}
