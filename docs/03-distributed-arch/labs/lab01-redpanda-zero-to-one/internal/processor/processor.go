package processor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/event"
	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/idempotency"
)

// IncomingRecord 是对底层 Kafka/Redpanda 记录的最小抽象，
// 使得核心业务处理与重试/DLQ 逻辑完全解耦于网络 Broker，可以高速执行纯单元测试与 -race 检测。
type IncomingRecord struct {
	Topic     string
	Partition int32
	Offset    int64
	Key       []byte
	Value     []byte
}

// DLQMessage 封装了送入死信队列的完整诊断上下文。
type DLQMessage struct {
	OriginalTopic     string
	OriginalPartition int32
	OriginalOffset    int64
	Key               []byte
	Value             []byte
	Reason            string
	Attempts          int
	FailedAt          time.Time
}

// Headers 生成标准化的死信诊断 Header，方便在 Redpanda Console 中一眼排查根因。
func (m DLQMessage) Headers() map[string]string {
	return map[string]string{
		"x-dlq-original-topic":     m.OriginalTopic,
		"x-dlq-original-partition": strconv.FormatInt(int64(m.OriginalPartition), 10),
		"x-dlq-original-offset":    strconv.FormatInt(m.OriginalOffset, 10),
		"x-dlq-reason":             m.Reason,
		"x-dlq-attempts":           strconv.Itoa(m.Attempts),
		"x-dlq-failed-at":          m.FailedAt.Format(time.RFC3339),
	}
}

// DLQPublisher 定义将不可处理消息写入死信队列的端口。
type DLQPublisher interface {
	PublishDLQ(ctx context.Context, msg DLQMessage) error
}

// BusinessHandler 表示真正的订单履约业务函数（例如写数据库、调库存 gRPC）。
type BusinessHandler func(ctx context.Context, evt event.OrderEvent) error

// Outcome 清晰表达单条记录的最终处置去向，便于统计指标与日志观测。
type Outcome string

const (
	OutcomeProcessed Outcome = "PROCESSED"
	OutcomeDuplicate Outcome = "DUPLICATE_SKIPPED"
	OutcomeSentToDLQ Outcome = "SENT_TO_DLQ"
)

// Result 返回单条记录的处理结果摘要。
type Result struct {
	Outcome  Outcome
	Event    event.OrderEvent
	Attempts int
	Reason   string
}

// Config 控制处理器行为（幂等开关、重试次数、指数退避基准时长）。
type Config struct {
	EnableIdempotency bool
	MaxRetries        int           // 瞬时故障最大重试次数（不含首次执行）
	BaseBackoff       time.Duration // 首次重试基础等待时间，后续按 2^n 翻倍
}

// Processor 实现了生产级 MQ 消费状态机：
// 1. 解析校验（毒丸直接送 DLQ，不浪费重试且不阻塞分区）
// 2. 幂等去重拦截（重复事件直接标记为安全跳过）
// 3. 瞬时错误带退避重试（超限后送 DLQ 并释放幂等锁，等待后续修复重放）
// 4. 只有当“业务成功”或“DLQ 确认落盘成功”时才返回 nil 错误，允许外层提交 Offset。
type Processor struct {
	cfg     Config
	store   idempotency.Store
	dlq     DLQPublisher
	handler BusinessHandler
}

// New 构造一个生产级事件处理器。
func New(cfg Config, store idempotency.Store, dlq DLQPublisher, handler BusinessHandler) (*Processor, error) {
	if handler == nil {
		return nil, errors.New("business handler is required")
	}
	if cfg.EnableIdempotency && store == nil {
		return nil, errors.New("idempotency store is required when EnableIdempotency is true")
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if cfg.BaseBackoff <= 0 {
		cfg.BaseBackoff = 100 * time.Millisecond
	}
	return &Processor{
		cfg:     cfg,
		store:   store,
		dlq:     dlq,
		handler: handler,
	}, nil
}

// Process 处理单条来自 Redpanda 的记录。
// 返回 nil 表示外层消费者可以安全提交该条记录的 Offset；
// 返回非 nil 错误（例如 ctx 取消或连 DLQ 都写入失败）表示外层严禁提交 Offset！
func (p *Processor) Process(ctx context.Context, rec IncomingRecord) (Result, error) {
	// Step 1: 解码与校验。格式损坏或业务字段非法的毒丸消息，零重试直接转入 DLQ。
	evt, err := event.DecodeAndValidate(rec.Value)
	if err != nil {
		if errors.Is(err, event.ErrPoisonPayload) {
			if dlqErr := p.routeToDLQ(ctx, rec, err.Error(), 1); dlqErr != nil {
				return Result{}, fmt.Errorf("route poison record to dlq: %w", dlqErr)
			}
			return Result{
				Outcome:  OutcomeSentToDLQ,
				Attempts: 1,
				Reason:   err.Error(),
			}, nil
		}
		return Result{}, err
	}

	// Step 2: 幂等去重校验。
	if p.cfg.EnableIdempotency {
		claimed, claimErr := p.store.TryClaim(ctx, evt.EventID)
		if claimErr != nil {
			return Result{}, fmt.Errorf("idempotency check failed: %w", claimErr)
		}
		if !claimed {
			return Result{
				Outcome:  OutcomeDuplicate,
				Event:    evt,
				Attempts: 0,
				Reason:   "already processed by idempotency store",
			}, nil
		}
	}

	// Step 3: 执行业务，并对可重试瞬时错误执行有限次指数退避重试。
	var lastErr error
	maxAttempts := 1 + p.cfg.MaxRetries

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			p.releaseQuietly(evt.EventID)
			return Result{}, err
		}

		lastErr = p.handler(ctx, evt)
		if lastErr == nil {
			return Result{
				Outcome:  OutcomeProcessed,
				Event:    evt,
				Attempts: attempt,
			}, nil
		}

		// 若业务处理显式识别为不可重试毒丸错误，立即终止重试进入 DLQ。
		if errors.Is(lastErr, event.ErrPoisonPayload) {
			break
		}

		// 若还有重试额度，执行指数退避（200ms -> 400ms -> 800ms），并随时响应 ctx 优雅取消。
		if attempt < maxAttempts {
			wait := p.cfg.BaseBackoff << (attempt - 1)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				p.releaseQuietly(evt.EventID)
				return Result{}, ctx.Err()
			case <-timer.C:
			}
		}
	}

	// Step 4: 业务彻底失败。先释放非事务幂等占位，确保未来从 DLQ 重放时能被正常处理！
	p.releaseQuietly(evt.EventID)

	reason := fmt.Sprintf("exhausted %d attempts: %v", maxAttempts, lastErr)
	if errors.Is(lastErr, event.ErrPoisonPayload) {
		reason = lastErr.Error()
	}

	if dlqErr := p.routeToDLQ(ctx, rec, reason, maxAttempts); dlqErr != nil {
		return Result{}, fmt.Errorf("route failed record to dlq: %w", dlqErr)
	}

	return Result{
		Outcome:  OutcomeSentToDLQ,
		Event:    evt,
		Attempts: maxAttempts,
		Reason:   reason,
	}, nil
}

func (p *Processor) routeToDLQ(ctx context.Context, rec IncomingRecord, reason string, attempts int) error {
	if p.dlq == nil {
		return fmt.Errorf("dlq publisher is nil; cannot drop failed record: %s", reason)
	}
	return p.dlq.PublishDLQ(ctx, DLQMessage{
		OriginalTopic:     rec.Topic,
		OriginalPartition: rec.Partition,
		OriginalOffset:    rec.Offset,
		Key:               rec.Key,
		Value:             rec.Value,
		Reason:            reason,
		Attempts:          attempts,
		FailedAt:          time.Now().UTC(),
	})
}

func (p *Processor) releaseQuietly(eventID string) {
	if p.cfg.EnableIdempotency && p.store != nil {
		// 使用独立短超时上下文，确保即使外层 ctx 已被取消也能把占位锁清理干净
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.store.Release(releaseCtx, eventID)
	}
}
