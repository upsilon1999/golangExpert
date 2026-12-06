package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// Publisher 抽象下游消息队列投递接口（在 FlashFlow V2 中对接 Redpanda / franz-go）。
type Publisher interface {
	Publish(ctx context.Context, topic string, key string, payload []byte) error
}

// RelayConfig 配置 Outbox Relay 中继器的轮询与重试策略。
type RelayConfig struct {
	WorkerID     string
	PollInterval time.Duration
	BatchSize    int
	ClaimLease   time.Duration
	MaxRetries   int
	RetryBackoff time.Duration
	Logger       *slog.Logger
}

// Relay 周期性扫描 outbox_events 本地消息表，将 PENDING 事件可靠投递到 MQ。
// 即使 MQ 短暂宕机，业务下单依然 100% 丝滑成功；待 MQ 恢复后，Relay 会自动把积压事件全部补发，达成最终一致。
type Relay struct {
	store     Store
	publisher Publisher
	cfg       RelayConfig
}

func NewRelay(store Store, publisher Publisher, cfg RelayConfig) *Relay {
	if cfg.WorkerID == "" {
		cfg.WorkerID = "relay-1"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 100 * time.Millisecond
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 50
	}
	if cfg.ClaimLease <= 0 {
		cfg.ClaimLease = 5 * time.Second
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 5
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 100 * time.Millisecond
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Relay{
		store:     store,
		publisher: publisher,
		cfg:       cfg,
	}
}

// RunOnce 执行一轮扫描与投递，返回本轮成功投递的事件数（便于测试与精确控制）。
func (r *Relay) RunOnce(ctx context.Context) (int, error) {
	events, err := r.store.ClaimPendingBatch(ctx, r.cfg.WorkerID, r.cfg.BatchSize, r.cfg.ClaimLease)
	if err != nil {
		return 0, fmt.Errorf("claim pending outbox batch: %w", err)
	}

	sentCount := 0
	for _, evt := range events {
		if ctx.Err() != nil {
			return sentCount, ctx.Err()
		}

		// 以 AggregateID（即 OrderID）作为 Partition Key，保证同一订单的所有事件落入同一分区严格有序！
		pubErr := r.publisher.Publish(ctx, evt.Topic, evt.AggregateID, evt.Payload)
		if pubErr != nil {
			// 指数退避计算下次重试时间，避免 MQ 宕机期间把数据库和网络打成死循环风暴
			backoff := r.cfg.RetryBackoff << min(evt.RetryCount, 5)
			nextRetry := time.Now().Add(backoff)
			_ = r.store.MarkFailed(ctx, evt.ID, pubErr.Error(), r.cfg.MaxRetries, nextRetry)
			r.cfg.Logger.Warn("outbox publish failed, scheduled retry",
				"worker", r.cfg.WorkerID,
				"event_id", evt.ID,
				"retry_count", evt.RetryCount+1,
				"err", pubErr,
			)
			continue
		}

		if err := r.store.MarkSent(ctx, evt.ID); err != nil {
			return sentCount, fmt.Errorf("mark event %d sent: %w", evt.ID, err)
		}
		sentCount++
	}
	return sentCount, nil
}

// Run 持续轮询直到 ctx 被取消（支持优雅退出）。
func (r *Relay) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if _, err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
				r.cfg.Logger.Error("outbox relay poll error", "worker", r.cfg.WorkerID, "err", err)
			}
		}
	}
}
