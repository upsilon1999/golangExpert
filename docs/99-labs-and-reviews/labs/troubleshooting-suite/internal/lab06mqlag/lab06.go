package lab06mqlag

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// Message 模拟 Kafka / Redpanda 单分区内的日志消息。
type Message struct {
	Topic     string
	Partition int
	Offset    int64
	Key       string
	Payload   string
}

// DLQRecord 记录被隔离到死信队列（Dead Letter Queue）的毒丸消息及其诊断上下文。
type DLQRecord struct {
	OriginalTopic     string
	OriginalPartition int
	OriginalOffset    int64
	Payload           string
	Reason            string
}

// OrderPaidEvent 业务事件载荷。
type OrderPaidEvent struct {
	EventID     string `json:"event_id"`
	OrderID     string `json:"order_id"`
	AmountCents int64  `json:"amount_cents"`
}

// Result 记录 Lab 6 毒丸队头阻塞（Lag 飙升）与重复消费双扣的量化对比结果。
type Result struct {
	TotalMessages     int
	CommittedOffset   int64
	RemainingLag      int64
	DLQCount          int
	UniqueOrdersPaid  int
	TotalChargedCents int64
	DoubleChargeCount int
}

// MockLedger 模拟下游账本/积分服务。
type MockLedger struct {
	mu           sync.Mutex
	seenEvents   map[string]bool
	chargedCount map[string]int
	totalCents   int64
}

func NewMockLedger() *MockLedger {
	return &MockLedger{
		seenEvents:   make(map[string]bool),
		chargedCount: make(map[string]int),
	}
}

// ChargeNonIdempotent ❌ 反模式：无幂等去重表，MQ At-least-once 重投同一条消息时直接双倍扣款/发积分！
func (l *MockLedger) ChargeNonIdempotent(evt OrderPaidEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.chargedCount[evt.OrderID]++
	l.totalCents += evt.AmountCents
}

// ChargeIdempotent ✅ 生产级修复：基于 event_id 唯一约束（类似 PostgreSQL INSERT ... ON CONFLICT DO NOTHING）实现幂等！
func (l *MockLedger) ChargeIdempotent(evt OrderPaidEvent) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seenEvents[evt.EventID] {
		return false // 重复投递，安全跳过
	}
	l.seenEvents[evt.EventID] = true
	l.chargedCount[evt.OrderID]++
	l.totalCents += evt.AmountCents
	return true
}

func (l *MockLedger) Stats() (uniqueOrders int, totalCents int64, doubleCharges int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, cnt := range l.chargedCount {
		uniqueOrders++
		if cnt > 1 {
			doubleCharges += cnt - 1
		}
	}
	return uniqueOrders, l.totalCents, doubleCharges
}

// BuildScenarioMessages 构造一个包含以下真实线上要素的分区日志流：
// - Offset 0..4：正常订单支付事件（共 5 笔，每笔 1000 分）；
// - Offset 5：1 条 JSON 格式损坏的“毒丸消息（Poison Pill）”；
// - Offset 6..19：毒丸后面还有 14 笔完全正常的订单（每笔 1000 分）；
// - 额外模拟一次 Rebalance 导致 Offset 0..2 被重复投递（At-least-once 常态）。
func BuildScenarioMessages() (partition []Message, redelivered []Message) {
	for i := 0; i < 20; i++ {
		if i == 5 {
			partition = append(partition, Message{
				Topic:     "order.paid",
				Partition: 0,
				Offset:    int64(i),
				Key:       "bad-order",
				Payload:   `{"event_id":"evt-bad","order_id": BROKEN_JSON`, // ❌ 毒丸消息
			})
			continue
		}
		evt := OrderPaidEvent{
			EventID:     fmt.Sprintf("evt-%03d", i),
			OrderID:     fmt.Sprintf("ord-%03d", i),
			AmountCents: 1000,
		}
		raw, _ := json.Marshal(evt)
		partition = append(partition, Message{
			Topic:     "order.paid",
			Partition: 0,
			Offset:    int64(i),
			Key:       evt.OrderID,
			Payload:   string(raw),
		})
	}
	// 模拟 Rebalance / 未提交前崩溃引起的重复投递（前 3 条重放）
	redelivered = append(redelivered, partition[0], partition[1], partition[2])
	return partition, redelivered
}

// RunComparison 对比：
// - Buggy 消费者：遇到 Offset 5 毒丸无限死循环重试（队头阻塞，剩余 15 条全部 Lag 堆积！），且重投时无幂等导致双倍入账；
// - Fixed 消费者：最多重试 3 次后将不可恢复毒丸送入 DLQ 并推进 Offset（Lag 清零），同时用幂等去重表拦截 100% 重复消费！
func RunComparison() (buggy Result, fixed Result, dlq []DLQRecord) {
	partition, redelivered := BuildScenarioMessages()
	leo := int64(len(partition)) // Log End Offset = 20

	// 1. Buggy 消费者：无限重试卡死在毒丸 + 无幂等去重
	buggyLedger := NewMockLedger()
	var buggyCommitted int64 = -1
	// 先模拟收到 Rebalance 重投的 3 条旧消息
	for _, msg := range redelivered {
		var evt OrderPaidEvent
		if err := json.Unmarshal([]byte(msg.Payload), &evt); err == nil {
			buggyLedger.ChargeNonIdempotent(evt)
		}
	}
	// 开始顺序消费分区
	const maxStuckLoops = 5 // 演示中防测试死循环的观测上限，真实线上是永不退出的 while(true)
	for _, msg := range partition {
		var evt OrderPaidEvent
		stuck := false
		for attempt := 0; attempt < maxStuckLoops; attempt++ {
			if err := json.Unmarshal([]byte(msg.Payload), &evt); err != nil {
				stuck = true
				continue // ❌ 遇到 JSON 毒丸无限原地重试，永远不提交 Offset，后面 14 条正常消息全部饿死！
			}
			stuck = false
			break
		}
		if stuck {
			break // 分区彻底卡死在毒丸 Offset 5！
		}
		buggyLedger.ChargeNonIdempotent(evt)
		buggyCommitted = msg.Offset + 1
	}
	bUnique, bCents, bDouble := buggyLedger.Stats()
	buggy = Result{
		TotalMessages:     len(partition),
		CommittedOffset:   buggyCommitted,
		RemainingLag:      leo - buggyCommitted,
		DLQCount:          0,
		UniqueOrdersPaid:  bUnique,
		TotalChargedCents: bCents,
		DoubleChargeCount: bDouble,
	}

	// 2. Fixed 消费者：显式区分不可恢复解析错（直接转 DLQ 并推进 Offset）+ 幂等去重表 + 手动 Commit
	fixedLedger := NewMockLedger()
	var fixedCommitted int64
	processFixed := func(msg Message) error {
		var evt OrderPaidEvent
		if err := json.Unmarshal([]byte(msg.Payload), &evt); err != nil {
			return fmt.Errorf("non-retryable poison pill: %w", err)
		}
		fixedLedger.ChargeIdempotent(evt)
		return nil
	}

	// 同样先经历 Rebalance 重投 3 条消息
	for _, msg := range redelivered {
		_ = processFixed(msg)
	}
	// 消费完整分区
	for _, msg := range partition {
		if err := processFixed(msg); err != nil {
			// ✅ 不可恢复毒丸消息：保留原始元数据送入 DLQ，然后提交 Offset 放行后续正常订单！
			dlq = append(dlq, DLQRecord{
				OriginalTopic:     msg.Topic,
				OriginalPartition: msg.Partition,
				OriginalOffset:    msg.Offset,
				Payload:           msg.Payload,
				Reason:            errors.Unwrap(err).Error(),
			})
		}
		fixedCommitted = msg.Offset + 1
	}

	fUnique, fCents, fDouble := fixedLedger.Stats()
	fixed = Result{
		TotalMessages:     len(partition),
		CommittedOffset:   fixedCommitted,
		RemainingLag:      leo - fixedCommitted,
		DLQCount:          len(dlq),
		UniqueOrdersPaid:  fUnique,
		TotalChargedCents: fCents,
		DoubleChargeCount: fDouble,
	}

	return buggy, fixed, dlq
}
