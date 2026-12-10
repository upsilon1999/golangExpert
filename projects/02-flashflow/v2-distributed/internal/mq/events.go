package mq

import "time"

// OrderCreatedEvent 是 order-api 写入 Outbox 表、经 Relay 发往 Redpanda、再由 order-consumer 消费的标准化领域事件。
type OrderCreatedEvent struct {
	EventID         string    `json:"event_id"`
	OrderNo         string    `json:"order_no"`
	UserID          int64     `json:"user_id"`
	ProductID       int64     `json:"product_id"`
	Quantity        int32     `json:"quantity"`
	UnitPriceCents  int64     `json:"unit_price_cents"`
	TotalCents      int64     `json:"total_cents"`
	IdempotencyKey  string    `json:"idempotency_key"`
	SimulateDelayMs int32     `json:"simulate_delay_ms,omitempty"`
	OccurredAt      time.Time `json:"occurred_at"`
}

// DLQEnvelope 死信队列（Dead Letter Queue）消息信封：
// 当某条消息超过最大重试次数仍失败时，携带完整上下文与错误原因投递至 flashflow.order.dlq，
// 避免“毒丸消息（Poison Pill）”永久卡死整个 Kafka Partition。
type DLQEnvelope struct {
	OriginalTopic     string    `json:"original_topic"`
	OriginalPartition int32     `json:"original_partition"`
	OriginalOffset    int64     `json:"original_offset"`
	EventID           string    `json:"event_id"`
	OrderNo           string    `json:"order_no"`
	ErrorReason       string    `json:"error_reason"`
	RetryAttempts     int       `json:"retry_attempts"`
	Payload           string    `json:"payload"`
	FailedAt          time.Time `json:"failed_at"`
}
