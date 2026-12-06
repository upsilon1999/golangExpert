package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrPoisonPayload 表示消息内容本身格式损坏或违反业务不变式（不可重试的毒丸错误）。
// 遇到此类错误重试 100 次结果依然失败，必须立即路由到死信队列（DLQ）并提交原 Offset，
// 绝对不能阻塞整个 Partition 的后续正常消息。
var ErrPoisonPayload = errors.New("poison payload")

// OrderEvent 是本实验在 Redpanda 中流转的标准订单领域事件。
// 注意：EventID 是生产者生成的全局唯一业务事件标识，专门用于消费者幂等去重；
// 绝对不能把 Kafka 的 (partition, offset) 当作业务唯一键。
type OrderEvent struct {
	EventID     string    `json:"event_id"`
	OrderID     string    `json:"order_id"`
	UserID      string    `json:"user_id"`
	Status      string    `json:"status"`       // CREATED / PAID / PACKED / SHIPPED / DELIVERED
	AmountCents int64     `json:"amount_cents"` // 金额统一用“分”(int64)，避免浮点数精度问题
	OccurredAt  time.Time `json:"occurred_at"`
}

// DecodeAndValidate 解析并校验原始消息字节流。
// 任何 JSON 语法错误或核心业务字段非法都会被包装为 ErrPoisonPayload，
// 供上层 Processor 通过 errors.Is(err, event.ErrPoisonPayload) 精准分流到 DLQ。
func DecodeAndValidate(raw []byte) (OrderEvent, error) {
	if len(raw) == 0 {
		return OrderEvent{}, fmt.Errorf("%w: empty payload", ErrPoisonPayload)
	}

	var evt OrderEvent
	if err := json.Unmarshal(raw, &evt); err != nil {
		return OrderEvent{}, fmt.Errorf("%w: invalid json: %v", ErrPoisonPayload, err)
	}

	if strings.TrimSpace(evt.EventID) == "" {
		return OrderEvent{}, fmt.Errorf("%w: missing event_id", ErrPoisonPayload)
	}
	if strings.TrimSpace(evt.OrderID) == "" {
		return OrderEvent{}, fmt.Errorf("%w: missing order_id", ErrPoisonPayload)
	}
	if strings.TrimSpace(evt.Status) == "" {
		return OrderEvent{}, fmt.Errorf("%w: missing status", ErrPoisonPayload)
	}
	if evt.AmountCents <= 0 {
		return OrderEvent{}, fmt.Errorf("%w: amount_cents must be > 0, got %d", ErrPoisonPayload, evt.AmountCents)
	}
	return evt, nil
}
