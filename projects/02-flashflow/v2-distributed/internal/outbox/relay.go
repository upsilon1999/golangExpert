package outbox

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/resilience"
	"example.com/flashflow-v2/internal/telemetry"
)

// OutboxStore 抽象 Relay 所需的最小数据库接口，便于零 PG 单元测试。
type OutboxStore interface {
	ClaimOutboxBatch(ctx context.Context, limit int32) ([]sqlc.OutboxEvent, error)
	MarkOutboxSent(ctx context.Context, id int64) error
	MarkOutboxRetry(ctx context.Context, arg sqlc.MarkOutboxRetryParams) error
	MarkOutboxDead(ctx context.Context, arg sqlc.MarkOutboxDeadParams) error
}

// Relay 周期性扫描 PostgreSQL outbox_events（使用 FOR UPDATE SKIP LOCKED），
// 将待发订单事件可靠投递至 Redpanda，并无缝续接 W3C traceparent 分布式链路。
type Relay struct {
	store        OutboxStore
	publisher    mq.Publisher
	batchSize    int32
	maxRetries   int32
	pollInterval time.Duration
	logger       *slog.Logger
}

func NewRelay(store OutboxStore, publisher mq.Publisher, batchSize, maxRetries int32, pollInterval time.Duration, logger *slog.Logger) *Relay {
	if batchSize <= 0 {
		batchSize = 50
	}
	if maxRetries <= 0 {
		maxRetries = 5
	}
	if pollInterval <= 0 {
		pollInterval = 80 * time.Millisecond
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Relay{
		store:        store,
		publisher:    publisher,
		batchSize:    batchSize,
		maxRetries:   maxRetries,
		pollInterval: pollInterval,
		logger:       logger,
	}
}

// Run 阻塞运行轮询循环，直到 ctx 被取消（支持优雅停机，当前批次处理完毕后退出）。
func (r *Relay) Run(ctx context.Context) {
	ticker := time.NewTicker(r.pollInterval)
	defer ticker.Stop()

	r.logger.Info("outbox relay started",
		"poll_interval", r.pollInterval.String(),
		"batch_size", r.batchSize,
		"max_retries", r.maxRetries,
	)

	for {
		// 若本轮满载拉取，立刻连续拉取下一批（积压期全速排空，空闲期按 ticker 休眠）
		processed, err := r.ProcessOnce(ctx)
		if err != nil && ctx.Err() == nil {
			r.logger.Warn("outbox relay batch error", "err", err)
		}
		if processed >= int(r.batchSize) && ctx.Err() == nil {
			continue
		}

		select {
		case <-ctx.Done():
			r.logger.Info("outbox relay stopped gracefully")
			return
		case <-ticker.C:
		}
	}
}

// ProcessOnce 拉取并投递一批待发事件，返回本轮处理的事件数。
func (r *Relay) ProcessOnce(ctx context.Context) (int, error) {
	events, err := r.store.ClaimOutboxBatch(ctx, r.batchSize)
	if err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}

	tracer := telemetry.Tracer("flashflow-outbox-relay")
	for _, ev := range events {
		// 关键：从数据库 trace_parent 还原 order-api 的父 SpanContext，跨异步表续接 Jaeger 链路！
		parentCtx := telemetry.ExtractTraceParent(ctx, ev.TraceParent)
		spanCtx, span := tracer.Start(parentCtx, "outbox.relay.publish",
			trace.WithSpanKind(trace.SpanKindProducer),
			trace.WithAttributes(
				attribute.String("messaging.system", "kafka"),
				attribute.String("messaging.destination.name", ev.Topic),
				attribute.String("outbox.event_id", ev.EventID),
				attribute.String("order.no", ev.AggregateID),
			),
		)

		headers := map[string]string{
			mq.HeaderEventID:     ev.EventID,
			mq.HeaderTraceParent: telemetry.InjectTraceParent(spanCtx),
		}

		pubCtx, cancel := context.WithTimeout(spanCtx, 5*time.Second)
		pubErr := r.publisher.Publish(pubCtx, ev.Topic, ev.PartitionKey, ev.Payload, headers)
		cancel()

		if pubErr != nil {
			span.RecordError(pubErr)
			span.SetStatus(otelcodes.Error, pubErr.Error())
			span.End()

			nextAttempt := ev.RetryCount + 1
			if nextAttempt >= r.maxRetries {
				_ = r.store.MarkOutboxDead(context.Background(), sqlc.MarkOutboxDeadParams{
					ID:        ev.ID,
					LastError: pubErr.Error(),
				})
				r.logger.Error("outbox event moved to DEAD after max retries",
					"event_id", ev.EventID,
					"order_no", ev.AggregateID,
					"retries", nextAttempt,
					"err", pubErr,
				)
			} else {
				delay := resilience.BackoffWithJitter(int(ev.RetryCount), 200*time.Millisecond, 10*time.Second)
				_ = r.store.MarkOutboxRetry(context.Background(), sqlc.MarkOutboxRetryParams{
					ID:          ev.ID,
					LastError:   pubErr.Error(),
					NextRetryAt: time.Now().Add(delay),
				})
				r.logger.Warn("outbox publish failed, scheduled retry",
					"event_id", ev.EventID,
					"retry_count", nextAttempt,
					"backoff", delay.String(),
					"err", pubErr,
				)
			}
			continue
		}

		if err := r.store.MarkOutboxSent(context.Background(), ev.ID); err != nil {
			r.logger.Warn("mark outbox sent failed (will be redelivered idempotently)",
				"event_id", ev.EventID, "err", err)
		}
		span.End()
	}

	return len(events), nil
}
