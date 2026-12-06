package outbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeMQPublisher struct {
	mu       sync.Mutex
	down     atomic.Bool
	failKey  string
	messages map[string]int // key -> publish count
}

func newFakeMQPublisher() *fakeMQPublisher {
	return &fakeMQPublisher{
		messages: make(map[string]int),
	}
}

func (p *fakeMQPublisher) Publish(_ context.Context, _ string, key string, _ []byte) error {
	if p.down.Load() {
		return errors.New("dial tcp localhost:19092: connection refused (MQ outage)")
	}
	if p.failKey != "" && key == p.failKey {
		return errors.New("broker rejected poison record")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages[key]++
	return nil
}

func (p *fakeMQPublisher) TotalPublished() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, n := range p.messages {
		total += n
	}
	return total
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestOutboxAtomicityNoGhostEventOnDBRollback(t *testing.T) {
	store := NewMemoryStore()
	store.SetFailNextDB(true)

	_, err := store.CreateOrderWithOutbox(context.Background(), Order{
		OrderID:        "ORD-FAIL-1",
		UserID:         "u-1",
		SkuID:          "SKU-1",
		Quantity:       1,
		IdempotencyKey: "idem-fail-1",
	}, "order.created")
	if !errors.Is(err, ErrInjectedDBFail) {
		t.Fatalf("expected ErrInjectedDBFail, got %v", err)
	}

	orders, events := store.Snapshot()
	if len(orders) != 0 || len(events) != 0 {
		t.Fatalf("DB rollback must leave 0 orders and 0 ghost events, got orders=%d events=%d",
			len(orders), len(events))
	}
}

func TestOutboxSurvivesMQOutageAndCatchesUp(t *testing.T) {
	store := NewMemoryStore()
	mq := newFakeMQPublisher()
	mq.down.Store(true) // 模拟 Redpanda 彻底宕机断网

	ctx := context.Background()
	for i := 1; i <= 5; i++ {
		_, err := store.CreateOrderWithOutbox(ctx, Order{
			OrderID:        fmt.Sprintf("ORD-%03d", i),
			UserID:         fmt.Sprintf("u-%d", i),
			SkuID:          "SKU-1001",
			Quantity:       1,
			IdempotencyKey: fmt.Sprintf("idem-%03d", i),
		}, "order.created")
		if err != nil {
			t.Fatalf("order creation must succeed even while MQ is down: %v", err)
		}
	}

	relay := NewRelay(store, mq, RelayConfig{
		WorkerID:     "relay-A",
		BatchSize:    10,
		MaxRetries:   5,
		RetryBackoff: 5 * time.Millisecond,
		Logger:       discardLogger(),
	})

	// MQ 宕机期间 Relay 尝试投递：0 条成功，事件安全保留在 PENDING 状态等待重试
	sent, err := relay.RunOnce(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sent != 0 || mq.TotalPublished() != 0 {
		t.Fatalf("expected 0 sent during MQ outage, got sent=%d", sent)
	}

	// 等待退避窗口过去，模拟 MQ 恢复上线
	time.Sleep(15 * time.Millisecond)
	mq.down.Store(false)

	sent, err = relay.RunOnce(ctx)
	if err != nil {
		t.Fatalf("unexpected error after MQ recovery: %v", err)
	}
	if sent != 5 || mq.TotalPublished() != 5 {
		t.Fatalf("expected all 5 buffered events flushed after MQ recovery, got sent=%d published=%d",
			sent, mq.TotalPublished())
	}

	_, events := store.Snapshot()
	for _, e := range events {
		if e.Status != StatusSent {
			t.Fatalf("expected event %d status=SENT, got %s", e.ID, e.Status)
		}
	}
}

func TestMultipleRelaysSkipLockedNoDuplicateClaim(t *testing.T) {
	store := NewMemoryStore()
	mq := newFakeMQPublisher()
	ctx := context.Background()

	const totalOrders = 40
	for i := 1; i <= totalOrders; i++ {
		_, err := store.CreateOrderWithOutbox(ctx, Order{
			OrderID:        fmt.Sprintf("ORD-CONC-%03d", i),
			UserID:         "u-1",
			SkuID:          "SKU-1",
			Quantity:       1,
			IdempotencyKey: fmt.Sprintf("idem-conc-%03d", i),
		}, "order.created")
		if err != nil {
			t.Fatalf("create order: %v", err)
		}
	}

	// 启动 4 个并发 Relay 实例模拟多副本部署（FOR UPDATE SKIP LOCKED）
	var wg sync.WaitGroup
	var totalSent atomic.Int64
	for w := 1; w <= 4; w++ {
		relay := NewRelay(store, mq, RelayConfig{
			WorkerID:   fmt.Sprintf("relay-%d", w),
			BatchSize:  5,
			ClaimLease: 5 * time.Second,
			Logger:     discardLogger(),
		})
		wg.Add(1)
		go func(r *Relay) {
			defer wg.Done()
			for {
				n, err := r.RunOnce(ctx)
				if err != nil {
					t.Errorf("relay run once: %v", err)
					return
				}
				if n == 0 {
					return
				}
				totalSent.Add(int64(n))
			}
		}(relay)
	}
	wg.Wait()

	if totalSent.Load() != totalOrders || mq.TotalPublished() != totalOrders {
		t.Fatalf("expected exact %d deliveries without duplicate claims, got sent=%d published=%d",
			totalOrders, totalSent.Load(), mq.TotalPublished())
	}
}

func TestPoisonEventTransitionsToDeadWithoutBlockingOthers(t *testing.T) {
	store := NewMemoryStore()
	mq := newFakeMQPublisher()
	mq.failKey = "ORD-POISON"
	ctx := context.Background()

	_, _ = store.CreateOrderWithOutbox(ctx, Order{OrderID: "ORD-POISON", IdempotencyKey: "k-p"}, "order.created")
	_, _ = store.CreateOrderWithOutbox(ctx, Order{OrderID: "ORD-GOOD", IdempotencyKey: "k-g"}, "order.created")

	relay := NewRelay(store, mq, RelayConfig{
		WorkerID:     "relay-poison-test",
		MaxRetries:   2,
		RetryBackoff: 5 * time.Millisecond,
		Logger:       discardLogger(),
	})

	// 第 1 轮：ORD-POISON 失败（retry=1），但同批次的 ORD-GOOD 丝毫不受阻塞立刻成功！
	sent, _ := relay.RunOnce(ctx)
	if sent != 1 {
		t.Fatalf("expected ORD-GOOD to succeed immediately, got sent=%d", sent)
	}

	// 第 2 轮：ORD-POISON 再次失败达到 maxRetries=2，自动标记 DEAD
	time.Sleep(15 * time.Millisecond)
	_, _ = relay.RunOnce(ctx)

	_, events := store.Snapshot()
	if events[0].Status != StatusDead || events[0].RetryCount != 2 {
		t.Fatalf("expected poison event DEAD with retry=2, got status=%s retry=%d",
			events[0].Status, events[0].RetryCount)
	}
	if events[1].Status != StatusSent {
		t.Fatalf("expected good event SENT, got %s", events[1].Status)
	}
}
