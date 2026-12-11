package case09mq

import (
	"encoding/json"
	"errors"
	"fmt"
)

var ErrMQBrokerDown = errors.New("mq broker temporarily unreachable")

type OrderEvent struct {
	EventID string `json:"event_id"`
	OrderID string `json:"order_id"`
	Amount  int64  `json:"amount"`
}

type OutboxRow struct {
	EventID string
	Payload []byte
	Sent    bool
}

type DualWriteEnv struct {
	Orders     []string
	Outbox     []OutboxRow
	MQQueue    [][]byte
	BrokerDown bool
}

// BuggyCreateOrderDualWrite 还原 AI 写的直接双写：
// 先写数据库成功提交，再去发 MQ；一旦此刻 MQ 网络抖动或进程崩溃，订单存在但下游永远收不到事件（永久悬空丢单）！
func BuggyCreateOrderDualWrite(env *DualWriteEnv, ev OrderEvent) error {
	env.Orders = append(env.Orders, ev.OrderID) // DB 已提交！
	if env.BrokerDown {
		// ❌ 坑 1：MQ 失败但 DB 已无法回滚，也没有 Outbox 补偿表，事件永久蒸发！
		return ErrMQBrokerDown
	}
	b, _ := json.Marshal(ev)
	env.MQQueue = append(env.MQQueue, b)
	return nil
}

// FixedCreateOrderOutbox 生产级修复：
// 订单写入与 Outbox 事件写入在同一个本地数据库事务中原子落盘；
// 即使 MQ 此时宕机，待 MQ 恢复后由 Relay 异步扫描未发 Outbox 记录补投递，达成最终一致。
func FixedCreateOrderOutbox(env *DualWriteEnv, ev OrderEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	// ✅ 修复 1：同库同事务原子落盘订单 + Outbox，彻底解耦外部 MQ 瞬时故障
	env.Orders = append(env.Orders, ev.OrderID)
	env.Outbox = append(env.Outbox, OutboxRow{
		EventID: ev.EventID,
		Payload: b,
		Sent:    false,
	})
	return nil
}

// RelayOutbox 模拟后台 Relay（实际 PG 中用 SELECT ... FOR UPDATE SKIP LOCKED 分批扫描）。
func RelayOutbox(env *DualWriteEnv) int {
	if env.BrokerDown {
		return 0
	}
	sent := 0
	for i := range env.Outbox {
		if env.Outbox[i].Sent {
			continue
		}
		env.MQQueue = append(env.MQQueue, env.Outbox[i].Payload)
		env.Outbox[i].Sent = true
		sent++
	}
	return sent
}

type DLQRecord struct {
	RawPayload string
	Reason     string
}

type ConsumerResult struct {
	ProcessedOrders int
	TotalCharged    int64
	DLQCount        int
	BlockedOnPoison bool
}

// BuggyConsumePartition 还原 AI 写的无幂等、无 DLQ 消费者：
// 1. 遇到 1 条畸形 JSON 毒丸就一直重试卡死在当前 Offset，后面正常消息全部饿死（队头阻塞）；
// 2. 遇到重复投递的同一 event_id 直接二次扣款！
func BuggyConsumePartition(messages [][]byte, maxAttempts int) ConsumerResult {
	res := ConsumerResult{}
	for _, raw := range messages {
		var ev OrderEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			// ❌ 坑 2：无限原地重试毒丸，耗尽尝试次数仍卡死整条分区！
			_ = maxAttempts
			res.BlockedOnPoison = true
			return res
		}
		// ❌ 坑 3：不做 event_id 幂等去重，重复投递直接双倍扣款！
		res.ProcessedOrders++
		res.TotalCharged += ev.Amount
	}
	return res
}

// FixedConsumePartition 生产级修复：
// 1. 解析/格式类不可恢复毒丸错误立刻转入 DLQ（附带原始载荷与错误原因）并推进 Offset，绝不阻塞健康消息；
// 2. 消费前查唯一约束去重表 processed_events(event_id)，保证 At-Least-Once 投递下的严格一次业务效果。
func FixedConsumePartition(messages [][]byte) (ConsumerResult, []DLQRecord) {
	res := ConsumerResult{}
	seen := make(map[string]struct{})
	var dlq []DLQRecord

	for _, raw := range messages {
		var ev OrderEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			dlq = append(dlq, DLQRecord{
				RawPayload: string(raw),
				Reason:     fmt.Sprintf("invalid_json: %v", err),
			})
			res.DLQCount++
			continue // ✅ 隔离毒丸，主车道零阻塞！
		}
		if _, dup := seen[ev.EventID]; dup {
			continue // ✅ 幂等跳过重复投递，严防双倍扣款！
		}
		seen[ev.EventID] = struct{}{}
		res.ProcessedOrders++
		res.TotalCharged += ev.Amount
	}
	return res, dlq
}

type Summary struct {
	BuggyOrderSavedButEventLost bool
	FixedOutboxDeliveredAfterUp bool
	BuggyBlockedOnPoison        bool
	BuggyDoubleCharged          int64
	FixedHealthyProcessed       int
	FixedExactCharged           int64
	FixedDLQCount               int
}

func RunDemo() Summary {
	// 1) 双写丢事件 vs Transactional Outbox
	ev := OrderEvent{EventID: "evt-1", OrderID: "ord-1", Amount: 500}

	envBuggy := &DualWriteEnv{BrokerDown: true}
	_ = BuggyCreateOrderDualWrite(envBuggy, ev)
	envBuggy.BrokerDown = false // MQ 随后恢复，但之前的事件已经彻底丢失！

	envFixed := &DualWriteEnv{BrokerDown: true}
	_ = FixedCreateOrderOutbox(envFixed, ev)
	envFixed.BrokerDown = false
	RelayOutbox(envFixed)

	// 2) 毒丸阻塞与重复消费对比：消息 1 正常 -> 消息 2 重复投递 -> 消息 3 毒丸 -> 消息 4 正常
	m1, _ := json.Marshal(OrderEvent{EventID: "evt-10", OrderID: "ord-10", Amount: 100})
	m2Dup, _ := json.Marshal(OrderEvent{EventID: "evt-10", OrderID: "ord-10", Amount: 100})
	m3Poison := []byte("{corrupted-json")
	m4Healthy, _ := json.Marshal(OrderEvent{EventID: "evt-11", OrderID: "ord-11", Amount: 200})

	buggyRes := BuggyConsumePartition([][]byte{m1, m2Dup, m3Poison, m4Healthy}, 3)
	fixedRes, _ := FixedConsumePartition([][]byte{m1, m2Dup, m3Poison, m4Healthy})

	return Summary{
		BuggyOrderSavedButEventLost: len(envBuggy.Orders) == 1 && len(envBuggy.MQQueue) == 0,
		FixedOutboxDeliveredAfterUp: len(envFixed.Orders) == 1 && len(envFixed.MQQueue) == 1,
		BuggyBlockedOnPoison:        buggyRes.BlockedOnPoison,
		BuggyDoubleCharged:          buggyRes.TotalCharged,
		FixedHealthyProcessed:       fixedRes.ProcessedOrders,
		FixedExactCharged:           fixedRes.TotalCharged,
		FixedDLQCount:               fixedRes.DLQCount,
	}
}
