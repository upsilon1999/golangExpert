package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/resilience"
	"example.com/flashflow-v2/internal/telemetry"
)

// TxRunner 抽象事务执行能力。
type TxRunner interface {
	Queries() sqlc.Querier
	InTx(ctx context.Context, fn func(q sqlc.Querier) error) error
}

// Processor 负责单条 Redpanda 订单事件的幂等履约处理：
//  1. 提取 Kafka Header 中的 W3C traceparent，续接 Jaeger 全链路；
//  2. 检查 consumed_events 幂等去重表（防 Rebalance 重复投递）；
//  3. 经由 CircuitBreaker + 指数退避重试 + Context Deadline 调用独立 inventory-rpc 核销 PG 库存；
//  4. 同事务落盘 consumed_events + 更新订单状态（confirmed / cancelled）；
//  5. 若遇到不可恢复错误或耗尽重试，投递死信队列（flashflow.order.dlq）后放行提交 Offset。
type Processor struct {
	store          TxRunner
	invClient      inventoryv1.InventoryServiceClient
	stockRollback  cache.SeckillStockStore
	dlqPublisher   mq.Publisher
	dlqTopic       string
	consumerGroup  string
	breaker        *resilience.CircuitBreaker
	maxRetries     int
	rpcTimeout     time.Duration
	logger         *slog.Logger
}

type ProcessorDeps struct {
	Store         TxRunner
	InvClient     inventoryv1.InventoryServiceClient
	StockRollback cache.SeckillStockStore
	DLQPublisher  mq.Publisher
	DLQTopic      string
	ConsumerGroup string
	Breaker       *resilience.CircuitBreaker
	MaxRetries    int
	RPCTimeout    time.Duration
	Logger        *slog.Logger
}

func NewProcessor(deps ProcessorDeps) *Processor {
	if deps.MaxRetries <= 0 {
		deps.MaxRetries = 3
	}
	if deps.RPCTimeout <= 0 {
		deps.RPCTimeout = 1500 * time.Millisecond
	}
	if deps.Breaker == nil {
		deps.Breaker = resilience.NewCircuitBreaker(5, 5*time.Second)
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.ConsumerGroup == "" {
		deps.ConsumerGroup = "flashflow-order-fulfillment"
	}
	return &Processor{
		store:         deps.Store,
		invClient:     deps.InvClient,
		stockRollback: deps.StockRollback,
		dlqPublisher:  deps.DLQPublisher,
		dlqTopic:      deps.DLQTopic,
		consumerGroup: deps.ConsumerGroup,
		breaker:       deps.Breaker,
		maxRetries:    deps.MaxRetries,
		rpcTimeout:    deps.RPCTimeout,
		logger:        deps.Logger,
	}
}

// HandleRecord 处理单条 Kafka Record。返回 nil 表示本条消息已完成（或已安全转入 DLQ），可以提交 Offset。
func (p *Processor) HandleRecord(ctx context.Context, rec *kgo.Record) error {
	traceParent := mq.RecordHeaderValue(rec, mq.HeaderTraceParent)
	parentCtx := telemetry.ExtractTraceParent(ctx, traceParent)

	tracer := telemetry.Tracer("flashflow-order-consumer")
	spanCtx, span := tracer.Start(parentCtx, "kafka.consume.order_created",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", rec.Topic),
			attribute.Int("messaging.kafka.partition", int(rec.Partition)),
			attribute.Int64("messaging.kafka.offset", rec.Offset),
		),
	)
	defer span.End()

	var ev mq.OrderCreatedEvent
	if err := json.Unmarshal(rec.Value, &ev); err != nil {
		// 格式彻底损坏的毒丸消息绝不重试，直接转入 DLQ 防止阻塞整个分区
		p.logger.ErrorContext(spanCtx, "poison pill message unmarshal failed, routing to DLQ",
			"offset", rec.Offset, "err", err)
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, "invalid json payload")
		return p.sendToDLQ(spanCtx, rec, mq.RecordHeaderValue(rec, mq.HeaderEventID), "", fmt.Sprintf("unmarshal error: %v", err), 0)
	}

	span.SetAttributes(
		attribute.String("outbox.event_id", ev.EventID),
		attribute.String("order.no", ev.OrderNo),
		attribute.Int64("product.id", ev.ProductID),
	)

	// 1. 快速幂等检查：若 event_id 已被消费过，直接跳过（防 Redpanda Rebalance 重复投递）
	alreadyConsumed, err := p.store.Queries().IsEventConsumed(spanCtx, ev.EventID)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("check consumed_events: %w", err)
	}
	if alreadyConsumed {
		span.SetAttributes(attribute.Bool("idempotency.skipped", true))
		p.logger.InfoContext(spanCtx, "duplicate event skipped idempotently",
			"event_id", ev.EventID, "order_no", ev.OrderNo, "trace_id", telemetry.TraceIDFromContext(spanCtx))
		return nil
	}

	// 2. 通过熔断器 + 带 Jitter 指数退避重试 + Context Deadline 调用独立库存 gRPC 服务
	var deductResp *inventoryv1.DeductStockResponse
	attempts := 0
	rpcErr := resilience.RetryWithBackoff(
		spanCtx,
		p.maxRetries,
		80*time.Millisecond,
		1*time.Second,
		isRetryableGRPCError,
		func(attempt int) error {
			attempts = attempt + 1
			return p.breaker.Execute(func() error {
				callCtx, cancel := context.WithTimeout(spanCtx, p.rpcTimeout)
				defer cancel()
				res, callErr := p.invClient.DeductStock(callCtx, &inventoryv1.DeductStockRequest{
					OrderNo:         ev.OrderNo,
					ProductId:       ev.ProductID,
					Quantity:        ev.Quantity,
					IdempotencyKey:  ev.IdempotencyKey,
					SimulateDelayMs: ev.SimulateDelayMs,
				})
				if callErr != nil {
					return callErr
				}
				deductResp = res
				return nil
			})
		},
	)

	if rpcErr != nil {
		span.RecordError(rpcErr)
		span.SetStatus(otelcodes.Error, rpcErr.Error())
		p.logger.ErrorContext(spanCtx, "inventory rpc failed after retries, routing to DLQ",
			"event_id", ev.EventID,
			"order_no", ev.OrderNo,
			"attempts", attempts,
			"breaker_state", p.breaker.State().String(),
			"trace_id", telemetry.TraceIDFromContext(spanCtx),
			"err", rpcErr,
		)
		return p.sendToDLQ(spanCtx, rec, ev.EventID, ev.OrderNo, rpcErr.Error(), attempts)
	}

	// 3. 根据库存核销结果决定最终订单状态，并在单一 PG 事务内原子落盘 consumed_events + orders.status
	targetOrderStatus := domain.OrderStatusConfirmed
	resultTag := "confirmed"
	switch deductResp.GetStatus() {
	case inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED,
		inventoryv1.DeductStatus_DEDUCT_STATUS_DUPLICATE_REQUEST:
		targetOrderStatus = domain.OrderStatusConfirmed
		resultTag = "confirmed"
	case inventoryv1.DeductStatus_DEDUCT_STATUS_INSUFFICIENT_STOCK,
		inventoryv1.DeductStatus_DEDUCT_STATUS_PRODUCT_NOT_FOUND:
		targetOrderStatus = domain.OrderStatusCancelled
		resultTag = "cancelled_no_stock"
		// 兜底补偿：若 PG 确认库存不足，尝试回补 Redis 预扣记录
		if p.stockRollback != nil {
			_, _ = p.stockRollback.Rollback(spanCtx, ev.ProductID, ev.IdempotencyKey)
		}
	default:
		return p.sendToDLQ(spanCtx, rec, ev.EventID, ev.OrderNo, "unexpected deduct status: "+deductResp.GetStatus().String(), attempts)
	}

	_, confirmSpan := tracer.Start(spanCtx, "pg.order.confirm")
	txErr := p.store.InTx(spanCtx, func(q sqlc.Querier) error {
		inserted, err := q.InsertConsumedEvent(spanCtx, sqlc.InsertConsumedEventParams{
			EventID:       ev.EventID,
			ConsumerGroup: p.consumerGroup,
			OrderNo:       ev.OrderNo,
			ProductID:     ev.ProductID,
			ResultStatus:  resultTag,
		})
		if err != nil {
			return fmt.Errorf("insert consumed_events: %w", err)
		}
		if inserted == 0 {
			// 并发重平衡极端竞态兜底：已由其他实例提交
			return nil
		}
		if _, err := q.UpdateOrderStatus(spanCtx, sqlc.UpdateOrderStatusParams{
			OrderNo: ev.OrderNo,
			Status:  targetOrderStatus,
		}); err != nil {
			return fmt.Errorf("update order status: %w", err)
		}
		return nil
	})
	if txErr != nil {
		confirmSpan.RecordError(txErr)
		confirmSpan.SetStatus(otelcodes.Error, txErr.Error())
		confirmSpan.End()
		span.RecordError(txErr)
		return fmt.Errorf("confirm order tx: %w", txErr)
	}
	confirmSpan.End()

	p.logger.InfoContext(spanCtx, "order fulfillment completed",
		"event_id", ev.EventID,
		"order_no", ev.OrderNo,
		"order_status", targetOrderStatus,
		"remaining_stock", deductResp.GetRemainingStock(),
		"trace_id", telemetry.TraceIDFromContext(spanCtx),
	)
	return nil
}

func (p *Processor) sendToDLQ(ctx context.Context, rec *kgo.Record, eventID, orderNo, reason string, attempts int) error {
	if p.dlqPublisher == nil || p.dlqTopic == "" {
		return nil
	}
	return mq.PublishDLQ(ctx, p.dlqPublisher, p.dlqTopic, mq.DLQEnvelope{
		OriginalTopic:     rec.Topic,
		OriginalPartition: rec.Partition,
		OriginalOffset:    rec.Offset,
		EventID:           eventID,
		OrderNo:           orderNo,
		ErrorReason:       reason,
		RetryAttempts:     attempts,
		Payload:           string(rec.Value),
		FailedAt:          time.Now().UTC(),
	})
}

// isRetryableGRPCError 判定哪些 gRPC 错误值得退避重试：
// 仅对网络瞬断/超时/过载/熔断重试，对 InvalidArgument 等客户端确定性错误立刻放弃。
func isRetryableGRPCError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, resilience.ErrCircuitOpen) {
		return true
	}
	st, ok := status.FromError(err)
	if !ok {
		return true
	}
	switch st.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted, codes.Internal:
		return true
	default:
		return false
	}
}
