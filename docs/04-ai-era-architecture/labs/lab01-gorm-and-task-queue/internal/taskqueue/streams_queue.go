package taskqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/redis/go-redis/v9"
)

// StreamMessage 表示从 Redis Streams 读取到的一条待处理作业消息。
type StreamMessage struct {
	ID      string
	Payload domain.RAGIngestPayload
}

// StreamsQueue 使用原生 go-redis/v9 封装 Redis Streams 消费者组作业队列，
// 直观展示：XADD -> XREADGROUP -> PEL(待确认列表) -> XAUTOCLAIM(崩溃孤儿接管) -> XACK。
type StreamsQueue struct {
	rdb    *redis.Client
	stream string
	group  string
	maxLen int64
}

func NewStreamsQueue(rdb *redis.Client, stream, group string, maxLen int64) *StreamsQueue {
	if maxLen <= 0 {
		maxLen = 10000
	}
	return &StreamsQueue{
		rdb:    rdb,
		stream: stream,
		group:  group,
		maxLen: maxLen,
	}
}

// EnsureGroup 幂等创建 Stream 与消费者组（BUSYGROUP 表示组已存在，安全忽略）。
// 使用 "0" 表示从 Stream 开头读取尚未被该组消费的历史消息。
func (q *StreamsQueue) EnsureGroup(ctx context.Context) error {
	err := q.rdb.XGroupCreateMkStream(ctx, q.stream, q.group, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return fmt.Errorf("xgroup create %s/%s: %w", q.stream, q.group, err)
	}
	return nil
}

// Publish 通过 XADD 追加作业消息，并配置近似最大长度裁剪（MAXLEN ~ N）防止无限撑爆 Redis 内存！
func (q *StreamsQueue) Publish(ctx context.Context, payload domain.RAGIngestPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal stream payload: %w", err)
	}
	id, err := q.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: q.stream,
		MaxLen: q.maxLen,
		Approx: true, // ~ 近似裁剪：释放整块 radix 节点，避免每次 XADD 精确扫描性能抖动
		Values: map[string]any{
			"doc_id":  payload.DocID,
			"payload": string(raw),
		},
	}).Result()
	if err != nil {
		return "", fmt.Errorf("xadd: %w", err)
	}
	return id, nil
}

// ConsumeNew 从消费者组拉取尚未分发给任何 Worker 的新消息（">" 符号）。
// 消息一经拉取就会进入该消费者的 PEL（Pending Entries List），直到显式调用 Ack 才会移出！
func (q *StreamsQueue) ConsumeNew(ctx context.Context, consumer string, count int64, block time.Duration) ([]StreamMessage, error) {
	streams, err := q.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    q.group,
		Consumer: consumer,
		Streams:  []string{q.stream, ">"},
		Count:    count,
		Block:    block,
	}).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil // 超时无新消息，正常情况
		}
		return nil, fmt.Errorf("xreadgroup: %w", err)
	}

	var out []StreamMessage
	for _, s := range streams {
		for _, m := range s.Messages {
			msg, parseErr := decodeStreamMessage(m)
			if parseErr != nil {
				return nil, parseErr
			}
			out = append(out, msg)
		}
	}
	return out, nil
}

// Ack 在业务真正落库成功后显式确认消息，将其从 PEL 中移除。
func (q *StreamsQueue) Ack(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := q.rdb.XAck(ctx, q.stream, q.group, ids...).Err(); err != nil {
		return fmt.Errorf("xack: %w", err)
	}
	return nil
}

// PendingCount 查看当前消费者组 PEL 中“已取走但尚未 Ack”的消息总数。
func (q *StreamsQueue) PendingCount(ctx context.Context) (int64, error) {
	info, err := q.rdb.XPending(ctx, q.stream, q.group).Result()
	if err != nil {
		return 0, fmt.Errorf("xpending: %w", err)
	}
	return info.Count, nil
}

// ReclaimOrphans 使用 Redis 6.2+ 的 XAUTOCLAIM 接管那些“被挂掉的 Worker 领走超过 minIdle 时间仍未 Ack”的孤儿任务！
func (q *StreamsQueue) ReclaimOrphans(ctx context.Context, newConsumer string, minIdle time.Duration, count int64) ([]StreamMessage, error) {
	msgs, _, err := q.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   q.stream,
		Group:    q.group,
		Consumer: newConsumer,
		MinIdle:  minIdle,
		Start:    "0-0",
		Count:    count,
	}).Result()
	if err != nil {
		return nil, fmt.Errorf("xautoclaim: %w", err)
	}

	out := make([]StreamMessage, 0, len(msgs))
	for _, m := range msgs {
		msg, parseErr := decodeStreamMessage(m)
		if parseErr != nil {
			return nil, parseErr
		}
		out = append(out, msg)
	}
	return out, nil
}

func decodeStreamMessage(m redis.XMessage) (StreamMessage, error) {
	raw, ok := m.Values["payload"].(string)
	if !ok {
		return StreamMessage{}, fmt.Errorf("message %s missing payload field", m.ID)
	}
	var p domain.RAGIngestPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return StreamMessage{}, fmt.Errorf("unmarshal stream message %s: %w", m.ID, err)
	}
	return StreamMessage{ID: m.ID, Payload: p}, nil
}
