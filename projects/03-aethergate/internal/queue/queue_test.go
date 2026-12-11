package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

func TestMemoryQueueDedupePriorityRetryAndDLQ(t *testing.T) {
	q := NewMemoryQueue(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. 测试 UniqueKey 防重
	ok1, err := q.Enqueue(ctx, domain.TaskEnvelope{
		ID:        "t-default",
		Type:      domain.TaskTypeRAGIngest,
		Priority:  domain.PriorityDefault,
		UniqueKey: "doc-1",
	}, time.Minute)
	if err != nil || !ok1 {
		t.Fatalf("first enqueue failed: ok=%v err=%v", ok1, err)
	}
	okDup, err := q.Enqueue(ctx, domain.TaskEnvelope{
		ID:        "t-default-dup",
		Type:      domain.TaskTypeRAGIngest,
		Priority:  domain.PriorityDefault,
		UniqueKey: "doc-1",
	}, time.Minute)
	if err != nil || okDup {
		t.Fatalf("expected duplicate enqueue to be skipped, got ok=%v err=%v", okDup, err)
	}

	// 2. 插入一条高优 critical 任务与一条永远失败的任务（验证 DLQ）
	_, _ = q.Enqueue(ctx, domain.TaskEnvelope{
		ID:       "t-critical",
		Type:     domain.TaskTypeAgentRun,
		Priority: domain.PriorityCritical,
	}, 0)
	_, _ = q.Enqueue(ctx, domain.TaskEnvelope{
		ID:         "t-fail",
		Type:       domain.TaskTypeRAGIngest,
		Priority:   domain.PriorityLow,
		MaxRetries: 2,
	}, 0)

	var mu sync.Mutex
	var order []string
	failAttempts := 0
	done := make(chan struct{})

	go func() {
		_ = q.RunConsumer(ctx, 1, func(_ context.Context, env domain.TaskEnvelope) error {
			mu.Lock()
			order = append(order, env.ID)
			if env.ID == "t-fail" {
				failAttempts++
				if failAttempts == 2 {
					defer close(done)
				}
				mu.Unlock()
				return errors.New("simulated upstream error")
			}
			mu.Unlock()
			return nil
		})
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for queue processing")
	}

	// 等一小会儿让 DLQ 写入完成
	time.Sleep(50 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(order) < 4 {
		t.Fatalf("expected >=4 executions (critical, default, fail x2), got %v", order)
	}
	if order[0] != "t-critical" {
		t.Fatalf("expected critical task to run first, got order %v", order)
	}
	if dlq := q.DLQItems(); len(dlq) != 1 || dlq[0].ID != "t-fail" {
		t.Fatalf("expected t-fail in DLQ, got %+v", dlq)
	}
}

func TestMemoryProgressNotifierSubscribeAndCleanup(t *testing.T) {
	bus := NewMemoryProgressNotifier()
	ch, unsub := bus.Subscribe(context.Background(), "run-1")

	if err := bus.Publish(context.Background(), domain.AgentProgressNotice{
		RunID:  "run-1",
		StepNo: 1,
		Status: domain.AgentStatusRunning,
	}); err != nil {
		t.Fatalf("publish err: %v", err)
	}

	select {
	case n := <-ch:
		if n.RunID != "run-1" || n.StepNo != 1 {
			t.Fatalf("unexpected notice: %+v", n)
		}
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for notice")
	}

	unsub()
	// 再次取消订阅应幂等不 panic
	unsub()
}
