package outbox

import (
	"context"
	"errors"
	"testing"

	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/telemetry"
)

type fakeOutboxStore struct {
	batch      []sqlc.OutboxEvent
	sentIDs    []int64
	retriedIDs []int64
	deadIDs    []int64
}

func (s *fakeOutboxStore) ClaimOutboxBatch(_ context.Context, _ int32) ([]sqlc.OutboxEvent, error) {
	out := s.batch
	s.batch = nil
	return out, nil
}
func (s *fakeOutboxStore) MarkOutboxSent(_ context.Context, id int64) error {
	s.sentIDs = append(s.sentIDs, id)
	return nil
}
func (s *fakeOutboxStore) MarkOutboxRetry(_ context.Context, arg sqlc.MarkOutboxRetryParams) error {
	s.retriedIDs = append(s.retriedIDs, arg.ID)
	return nil
}
func (s *fakeOutboxStore) MarkOutboxDead(_ context.Context, arg sqlc.MarkOutboxDeadParams) error {
	s.deadIDs = append(s.deadIDs, arg.ID)
	return nil
}

type fakePublisher struct {
	failErr error
	headers []map[string]string
}

func (p *fakePublisher) Publish(_ context.Context, _, _ string, _ []byte, headers map[string]string) error {
	p.headers = append(p.headers, headers)
	return p.failErr
}
func (p *fakePublisher) Close() {}

func TestRelayProcessOnce_SuccessRetryAndDead(t *testing.T) {
	shutdown, _ := telemetry.InitTracer(context.Background(), "relay-test", "", false, nil)
	defer func() { _ = shutdown(context.Background()) }()

	ctx, sp := telemetry.Tracer("api").Start(context.Background(), "seckill")
	origTP := telemetry.InjectTraceParent(ctx)
	origTraceID := telemetry.TraceIDFromContext(ctx)
	sp.End()

	// 1. 成功发送并透传 traceparent
	store := &fakeOutboxStore{
		batch: []sqlc.OutboxEvent{{
			ID: 1, EventID: "ev-1", AggregateID: "FF2-1", Topic: "flashflow.order.created",
			PartitionKey: "1", Payload: []byte(`{"order_no":"FF2-1"}`), TraceParent: origTP,
		}},
	}
	pub := &fakePublisher{}
	relay := NewRelay(store, pub, 10, 3, 0, nil)
	n, err := relay.ProcessOnce(context.Background())
	if err != nil || n != 1 || len(store.sentIDs) != 1 {
		t.Fatalf("expected 1 sent, n=%d sent=%v err=%v", n, store.sentIDs, err)
	}
	forwardedTP := pub.headers[0][mq.HeaderTraceParent]
	extracted := telemetry.ExtractTraceParent(context.Background(), forwardedTP)
	if got := telemetry.TraceIDFromContext(extracted); got != origTraceID {
		t.Fatalf("expected same trace id %s forwarded to kafka header, got %s", origTraceID, got)
	}

	// 2. 发送失败：未达上限 -> Retry；达到上限 -> DEAD
	store2 := &fakeOutboxStore{
		batch: []sqlc.OutboxEvent{
			{ID: 2, EventID: "ev-2", RetryCount: 0},
			{ID: 3, EventID: "ev-3", RetryCount: 2},
		},
	}
	pub2 := &fakePublisher{failErr: errors.New("broker down")}
	relay2 := NewRelay(store2, pub2, 10, 3, 0, nil)
	_, _ = relay2.ProcessOnce(context.Background())
	if len(store2.retriedIDs) != 1 || store2.retriedIDs[0] != 2 {
		t.Fatalf("expected id 2 retried, got %v", store2.retriedIDs)
	}
	if len(store2.deadIDs) != 1 || store2.deadIDs[0] != 3 {
		t.Fatalf("expected id 3 dead, got %v", store2.deadIDs)
	}
}
