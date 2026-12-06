package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/event"
	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/idempotency"
	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/processor"
)

type spyDLQ struct {
	mu      sync.Mutex
	msgs    []processor.DLQMessage
	failErr error
}

func (s *spyDLQ) PublishDLQ(_ context.Context, msg processor.DLQMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failErr != nil {
		return s.failErr
	}
	s.msgs = append(s.msgs, msg)
	return nil
}

func mustMarshalEvent(t *testing.T, evt event.OrderEvent) []byte {
	t.Helper()
	b, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return b
}

func TestProcessor_Scenarios(t *testing.T) {
	t.Run("正常消息与重复投递幂等拦截", func(t *testing.T) {
		store := idempotency.NewMemoryStore()
		dlq := &spyDLQ{}
		var execCount int

		proc, err := processor.New(processor.Config{
			EnableIdempotency: true,
			MaxRetries:        2,
			BaseBackoff:       5 * time.Millisecond,
		}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
			execCount++
			return nil
		})
		if err != nil {
			t.Fatalf("new processor: %v", err)
		}

		raw := mustMarshalEvent(t, event.OrderEvent{
			EventID:     "evt-1001-created",
			OrderID:     "ORD-1001",
			UserID:      "user-1",
			Status:      "CREATED",
			AmountCents: 9900,
			OccurredAt:  time.Now().UTC(),
		})
		rec := processor.IncomingRecord{Topic: "lab01.orders", Partition: 1, Offset: 0, Key: []byte("ORD-1001"), Value: raw}

		// 第一次消费：正常执行
		res1, err := proc.Process(context.Background(), rec)
		if err != nil {
			t.Fatalf("first process err: %v", err)
		}
		if res1.Outcome != processor.OutcomeProcessed || execCount != 1 {
			t.Fatalf("want PROCESSED & execCount=1, got %s & %d", res1.Outcome, execCount)
		}

		// 第二次重复投递（模拟崩溃未 Commit 或网络重发）：必须被幂等拦截，业务函数不再执行！
		recDup := rec
		recDup.Offset = 1
		res2, err := proc.Process(context.Background(), recDup)
		if err != nil {
			t.Fatalf("duplicate process err: %v", err)
		}
		if res2.Outcome != processor.OutcomeDuplicate || execCount != 1 {
			t.Fatalf("want DUPLICATE_SKIPPED & execCount=1, got %s & %d", res2.Outcome, execCount)
		}
	})

	t.Run("毒丸消息零重试直接进DLQ", func(t *testing.T) {
		store := idempotency.NewMemoryStore()
		dlq := &spyDLQ{}
		var called bool

		proc, err := processor.New(processor.Config{
			EnableIdempotency: true,
			MaxRetries:        3,
			BaseBackoff:       5 * time.Millisecond,
		}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
			called = true
			return nil
		})
		if err != nil {
			t.Fatalf("new processor: %v", err)
		}

		poisonCases := []struct {
			name string
			raw  []byte
		}{
			{name: "broken json", raw: []byte(`{"event_id": "bad-json`)},
			{name: "negative amount", raw: mustMarshalEvent(t, event.OrderEvent{
				EventID: "evt-bad-amount", OrderID: "ORD-BAD", Status: "CREATED", AmountCents: -50,
			})},
		}

		for idx, tc := range poisonCases {
			res, err := proc.Process(context.Background(), processor.IncomingRecord{
				Topic:     "lab01.orders",
				Partition: 2,
				Offset:    int64(idx),
				Value:     tc.raw,
			})
			if err != nil {
				t.Fatalf("[%s] unexpected err: %v", tc.name, err)
			}
			if res.Outcome != processor.OutcomeSentToDLQ {
				t.Fatalf("[%s] want SENT_TO_DLQ, got %s", tc.name, res.Outcome)
			}
		}

		if called {
			t.Fatalf("business handler should never be called for poison payloads")
		}
		if len(dlq.msgs) != 2 {
			t.Fatalf("expected 2 DLQ messages, got %d", len(dlq.msgs))
		}
		headers := dlq.msgs[0].Headers()
		if headers["x-dlq-original-topic"] != "lab01.orders" || headers["x-dlq-original-partition"] != "2" {
			t.Fatalf("unexpected DLQ diagnostic headers: %#v", headers)
		}
	})

	t.Run("瞬时错误重试后恢复成功", func(t *testing.T) {
		store := idempotency.NewMemoryStore()
		dlq := &spyDLQ{}
		var attempts int

		proc, err := processor.New(processor.Config{
			EnableIdempotency: true,
			MaxRetries:        3,
			BaseBackoff:       5 * time.Millisecond,
		}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
			attempts++
			if attempts < 3 {
				return errors.New("temporary db connection reset")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("new processor: %v", err)
		}

		raw := mustMarshalEvent(t, event.OrderEvent{
			EventID: "evt-retry-ok", OrderID: "ORD-RETRY", Status: "PAID", AmountCents: 5000,
		})
		res, err := proc.Process(context.Background(), processor.IncomingRecord{Topic: "lab01.orders", Value: raw})
		if err != nil {
			t.Fatalf("expected retry success, got err: %v", err)
		}
		if res.Outcome != processor.OutcomeProcessed || res.Attempts != 3 {
			t.Fatalf("want PROCESSED in 3 attempts, got %s in %d", res.Outcome, res.Attempts)
		}
		if len(dlq.msgs) != 0 {
			t.Fatalf("expected 0 DLQ messages, got %d", len(dlq.msgs))
		}
	})

	t.Run("瞬时错误超限进DLQ且释放幂等锁支持后续重放", func(t *testing.T) {
		store := idempotency.NewMemoryStore()
		dlq := &spyDLQ{}
		failMode := true

		proc, err := processor.New(processor.Config{
			EnableIdempotency: true,
			MaxRetries:        2,
			BaseBackoff:       5 * time.Millisecond,
		}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
			if failMode {
				return errors.New("downstream rpc unavailable")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("new processor: %v", err)
		}

		raw := mustMarshalEvent(t, event.OrderEvent{
			EventID: "evt-replayable", OrderID: "ORD-REPLAY", Status: "CREATED", AmountCents: 1200,
		})
		rec := processor.IncomingRecord{Topic: "lab01.orders", Partition: 0, Offset: 10, Value: raw}

		// 首次处理全部失败（1+2=3次）→ 进 DLQ
		res1, err := proc.Process(context.Background(), rec)
		if err != nil {
			t.Fatalf("expected routed to dlq without error, got: %v", err)
		}
		if res1.Outcome != processor.OutcomeSentToDLQ || res1.Attempts != 3 {
			t.Fatalf("want SENT_TO_DLQ with 3 attempts, got %s (%d)", res1.Outcome, res1.Attempts)
		}

		// 模拟下游恢复后，从 DLQ 重放同一条 event_id：因为之前释放了幂等锁，重放必须能正常执行成功！
		failMode = false
		res2, err := proc.Process(context.Background(), rec)
		if err != nil {
			t.Fatalf("replay err: %v", err)
		}
		if res2.Outcome != processor.OutcomeProcessed {
			t.Fatalf("expected replayed event to be PROCESSED, got %s", res2.Outcome)
		}
	})

	t.Run("连DLQ都写入失败时必须返回错误禁止Commit", func(t *testing.T) {
		store := idempotency.NewMemoryStore()
		dlq := &spyDLQ{failErr: errors.New("broker disconnected")}

		proc, err := processor.New(processor.Config{
			EnableIdempotency: true,
			MaxRetries:        0,
			BaseBackoff:       5 * time.Millisecond,
		}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
			return nil
		})
		if err != nil {
			t.Fatalf("new processor: %v", err)
		}

		_, err = proc.Process(context.Background(), processor.IncomingRecord{
			Topic: "lab01.orders",
			Value: []byte(`{invalid-json`),
		})
		if err == nil {
			t.Fatalf("expected non-nil error when DLQ publish fails so caller does NOT commit offset")
		}
	})
}

func TestProcessor_ConcurrentDuplicateRace(t *testing.T) {
	store, err := idempotency.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("new file store: %v", err)
	}
	dlq := &spyDLQ{}
	var businessRuns atomic.Int32

	proc, err := processor.New(processor.Config{
		EnableIdempotency: true,
		MaxRetries:        1,
		BaseBackoff:       5 * time.Millisecond,
	}, store, dlq, func(_ context.Context, _ event.OrderEvent) error {
		businessRuns.Add(1)
		return nil
	})
	if err != nil {
		t.Fatalf("new processor: %v", err)
	}

	raw := mustMarshalEvent(t, event.OrderEvent{
		EventID: "evt-race-001", OrderID: "ORD-RACE", Status: "CREATED", AmountCents: 8800,
	})
	rec := processor.IncomingRecord{Topic: "lab01.orders", Value: raw}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := proc.Process(context.Background(), rec); err != nil {
				t.Errorf("concurrent process err: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := businessRuns.Load(); got != 1 {
		t.Fatalf("expected business handler to execute exactly once, got %d", got)
	}
}
