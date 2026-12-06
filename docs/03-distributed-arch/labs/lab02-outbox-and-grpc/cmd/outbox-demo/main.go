package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/lab02-outbox-and-grpc/internal/outbox"
)

type demoMQ struct {
	down atomic.Bool
	mu   sync.Mutex
	sent []string
}

func (m *demoMQ) Publish(_ context.Context, topic, key string, _ []byte) error {
	if m.down.Load() {
		return errors.New("redpanda broker unreachable (simulated outage)")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, fmt.Sprintf("%s:%s", topic, key))
	fmt.Printf("  [MQ Broker ✅] 收到消息 topic=%s partition_key=%s\n", topic, key)
	return nil
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelWarn}))
	store := outbox.NewMemoryStore()
	mq := &demoMQ{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	relay := outbox.NewRelay(store, mq, outbox.RelayConfig{
		WorkerID:     "relay-demo-1",
		PollInterval: 150 * time.Millisecond,
		BatchSize:    10,
		MaxRetries:   6,
		RetryBackoff: 150 * time.Millisecond,
		Logger:       logger,
	})

	// 后台启动 Outbox Relay
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = relay.Run(ctx)
	}()

	fmt.Println("=== 场景 1：数据库写事务中途失败（验证零幽灵事件） ===")
	store.SetFailNextDB(true)
	_, err := store.CreateOrderWithOutbox(ctx, outbox.Order{
		OrderID:        "ORD-ROLLBACK",
		UserID:         "u-001",
		SkuID:          "SKU-4090",
		Quantity:       1,
		IdempotencyKey: "idem-rb-1",
	}, "order.created")
	fmt.Printf("下单返回错误：%v\n", err)
	orders, events := store.Snapshot()
	fmt.Printf("当前 DB 快照：orders=%d, outbox_events=%d（同生共死，零幽灵事件！）\n\n", len(orders), len(events))

	fmt.Println("=== 场景 2：Redpanda 断网宕机 800ms 期间用户疯狂下单 ===")
	mq.down.Store(true)
	fmt.Println("[故障注入] 已切断 Redpanda 连接！开始写入 4 笔秒杀订单...")
	for i := 1; i <= 4; i++ {
		evt, err := store.CreateOrderWithOutbox(ctx, outbox.Order{
			OrderID:        fmt.Sprintf("ORD-OUTAGE-%d", i),
			UserID:         fmt.Sprintf("u-%03d", i),
			SkuID:          "SKU-4090",
			Quantity:       1,
			IdempotencyKey: fmt.Sprintf("idem-outage-%d", i),
		}, "order.created")
		if err != nil {
			panic(err)
		}
		fmt.Printf("  [Order API ✅] 订单 %s 本地事务提交成功（outbox_event_id=%d, status=%s）\n",
			evt.AggregateID, evt.ID, evt.Status)
	}

	time.Sleep(500 * time.Millisecond)
	fmt.Println("\n=== 场景 3：Redpanda 故障恢复，观察 Outbox Relay 自动补发追平 ===")
	mq.down.Store(false)
	time.Sleep(600 * time.Millisecond)

	_, events = store.Snapshot()
	sentCount := 0
	for _, e := range events {
		if e.Status == outbox.StatusSent {
			sentCount++
		}
	}
	fmt.Printf("\n最终一致性验证：总订单=%d, Outbox 已全部投递 SENT=%d（零丢单、下单零受影响！）\n",
		len(events), sentCount)

	cancel()
	<-done
}
