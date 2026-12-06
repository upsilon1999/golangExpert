package outbox

import "time"

// EventStatus 表示 outbox_events 本地消息表的状态机流转：
// PENDING（待发送）→ SENT（已成功投递到 MQ）
//                 ↘ DEAD（超过最大重试次数，转人工排查/告警）
type EventStatus string

const (
	StatusPending EventStatus = "PENDING"
	StatusSent    EventStatus = "SENT"
	StatusDead    EventStatus = "DEAD"
)

// Order 业务主表实体（对应 PostgreSQL orders 表）。
type Order struct {
	OrderID        string    `json:"order_id"`
	UserID         string    `json:"user_id"`
	SkuID          string    `json:"sku_id"`
	Quantity       int32     `json:"quantity"`
	IdempotencyKey string    `json:"idempotency_key"`
	CreatedAt      time.Time `json:"created_at"`
}

// OutboxEvent 本地消息表实体（对应 PostgreSQL outbox_events 表）。
// 与 FlashFlow V2 设计文档保持 100% 字段对齐。
type OutboxEvent struct {
	ID          int64       `json:"id"`
	AggregateID string      `json:"aggregate_id"` // 通常为 OrderID，同时作为 Kafka/Redpanda Partition Key 保序
	Topic       string      `json:"topic"`        // 目标 Topic，例如 "order.created"
	Payload     []byte      `json:"payload"`      // JSON 或 Protobuf 序列化后的事件体
	Status      EventStatus `json:"status"`
	RetryCount  int         `json:"retry_count"`
	LastError   string      `json:"last_error,omitempty"`
	NextRetryAt time.Time   `json:"next_retry_at"`
	CreatedAt   time.Time   `json:"created_at"`
	SentAt      *time.Time  `json:"sent_at,omitempty"`
}
