package consumer

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/mq"
)

type fakeConsumerQuerier struct {
	sqlc.Querier
	mu       sync.Mutex
	consumed map[string]bool
	orders   map[string]string
}

type fakeConsumerStore struct {
	q *fakeConsumerQuerier
}

func newFakeConsumerStore() *fakeConsumerStore {
	return &fakeConsumerStore{
		q: &fakeConsumerQuerier{
			consumed: make(map[string]bool),
			orders:   map[string]string{"FF2-100": domain.OrderStatusPendingConfirm},
		},
	}
}

func (s *fakeConsumerStore) Queries() sqlc.Querier { return s.q }
func (s *fakeConsumerStore) InTx(_ context.Context, fn func(q sqlc.Querier) error) error {
	return fn(s.q)
}

func (q *fakeConsumerQuerier) IsEventConsumed(_ context.Context, eventID string) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.consumed[eventID], nil
}

func (q *fakeConsumerQuerier) InsertConsumedEvent(_ context.Context, arg sqlc.InsertConsumedEventParams) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.consumed[arg.EventID] {
		return 0, nil
	}
	q.consumed[arg.EventID] = true
	return 1, nil
}

func (q *fakeConsumerQuerier) UpdateOrderStatus(_ context.Context, arg sqlc.UpdateOrderStatusParams) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.orders[arg.OrderNo] = arg.Status
	return 1, nil
}

type fakeInvClient struct {
	calls int
	resp  *inventoryv1.DeductStockResponse
	err   error
}

func (c *fakeInvClient) DeductStock(_ context.Context, _ *inventoryv1.DeductStockRequest, _ ...grpc.CallOption) (*inventoryv1.DeductStockResponse, error) {
	c.calls++
	return c.resp, c.err
}
func (c *fakeInvClient) ReleaseStock(_ context.Context, _ *inventoryv1.ReleaseStockRequest, _ ...grpc.CallOption) (*inventoryv1.ReleaseStockResponse, error) {
	return &inventoryv1.ReleaseStockResponse{Released: true}, nil
}
func (c *fakeInvClient) GetStock(_ context.Context, _ *inventoryv1.GetStockRequest, _ ...grpc.CallOption) (*inventoryv1.GetStockResponse, error) {
	return &inventoryv1.GetStockResponse{}, nil
}

type fakeDLQPub struct {
	count int
}

func (p *fakeDLQPub) Publish(_ context.Context, _, _ string, _ []byte, _ map[string]string) error {
	p.count++
	return nil
}
func (p *fakeDLQPub) Close() {}

func TestProcessor_IdempotentFulfillmentAndDLQ(t *testing.T) {
	store := newFakeConsumerStore()
	invCli := &fakeInvClient{
		resp: &inventoryv1.DeductStockResponse{
			Status:         inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED,
			RemainingStock: 49,
		},
	}
	dlq := &fakeDLQPub{}
	proc := NewProcessor(ProcessorDeps{
		Store:        store,
		InvClient:    invCli,
		DLQPublisher: dlq,
		DLQTopic:     "flashflow.order.dlq",
		MaxRetries:   2,
		RPCTimeout:   200 * time.Millisecond,
	})

	payload, _ := json.Marshal(mq.OrderCreatedEvent{
		EventID: "ev-100", OrderNo: "FF2-100", UserID: 2, ProductID: 1, Quantity: 1, IdempotencyKey: "idem-100",
	})
	rec := &kgo.Record{Topic: "flashflow.order.created", Partition: 0, Offset: 1, Value: payload}

	// 1. 首次消费：调用 gRPC 核销并将订单推进为 confirmed
	if err := proc.HandleRecord(context.Background(), rec); err != nil {
		t.Fatalf("first handle failed: %v", err)
	}
	if store.q.orders["FF2-100"] != domain.OrderStatusConfirmed {
		t.Fatalf("expected order confirmed, got %s", store.q.orders["FF2-100"])
	}
	if invCli.calls != 1 {
		t.Fatalf("expected 1 rpc call, got %d", invCli.calls)
	}

	// 2. 模拟 Rebalance 重复投递同一条消息：直接被 consumed_events 拦截，不重复调 gRPC！
	if err := proc.HandleRecord(context.Background(), rec); err != nil {
		t.Fatalf("duplicate handle failed: %v", err)
	}
	if invCli.calls != 1 {
		t.Fatalf("expected duplicate event NOT to call inventory rpc again, calls=%d", invCli.calls)
	}

	// 3. 模拟下游永久故障 -> 重试耗尽后路由至 DLQ，返回 nil 不阻塞分区
	invCliFail := &fakeInvClient{err: status.Error(codes.Unavailable, "inventory service down")}
	procFail := NewProcessor(ProcessorDeps{
		Store:        newFakeConsumerStore(),
		InvClient:    invCliFail,
		DLQPublisher: dlq,
		DLQTopic:     "flashflow.order.dlq",
		MaxRetries:   2,
		RPCTimeout:   50 * time.Millisecond,
	})
	if err := procFail.HandleRecord(context.Background(), rec); err != nil {
		t.Fatalf("expected DLQ handling to return nil, got %v", err)
	}
	if dlq.count != 1 {
		t.Fatalf("expected 1 message sent to DLQ, got %d", dlq.count)
	}
}
