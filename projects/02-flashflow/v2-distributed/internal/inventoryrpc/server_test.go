package inventoryrpc

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/db/sqlc"
)

type fakeInvQuerier struct {
	sqlc.Querier
	mu         sync.Mutex
	stock      map[int64]int32
	total      map[int64]int32
	deductions map[string]string
}

func newFakeInvStore(productID int64, stock int32) *fakeInvStore {
	return &fakeInvStore{
		q: &fakeInvQuerier{
			stock:      map[int64]int32{productID: stock},
			total:      map[int64]int32{productID: stock},
			deductions: make(map[string]string),
		},
	}
}

type fakeInvStore struct {
	q *fakeInvQuerier
}

func (s *fakeInvStore) Queries() sqlc.Querier { return s.q }

func (s *fakeInvStore) InTx(_ context.Context, fn func(q sqlc.Querier) error) error {
	s.q.mu.Lock()
	defer s.q.mu.Unlock()
	// 简单快照用于事务回滚模拟
	stockBackup := make(map[int64]int32, len(s.q.stock))
	for k, v := range s.q.stock {
		stockBackup[k] = v
	}
	dedBackup := make(map[string]string, len(s.q.deductions))
	for k, v := range s.q.deductions {
		dedBackup[k] = v
	}
	if err := fn(s.q); err != nil {
		s.q.stock = stockBackup
		s.q.deductions = dedBackup
		return err
	}
	return nil
}

func (q *fakeInvQuerier) GetInventorySnapshot(_ context.Context, productID int64) (sqlc.Inventory, error) {
	avail, ok := q.stock[productID]
	if !ok {
		return sqlc.Inventory{}, pgx.ErrNoRows
	}
	return sqlc.Inventory{ProductID: productID, TotalStock: q.total[productID], AvailableStock: avail, Version: 1}, nil
}

func (q *fakeInvQuerier) InsertInventoryDeduction(_ context.Context, arg sqlc.InsertInventoryDeductionParams) (int64, error) {
	if _, exists := q.deductions[arg.IdempotencyKey]; exists {
		return 0, nil
	}
	q.deductions[arg.IdempotencyKey] = "deducted"
	return 1, nil
}

func (q *fakeInvQuerier) DeductInventoryStock(_ context.Context, arg sqlc.DeductInventoryStockParams) (sqlc.Inventory, error) {
	avail, ok := q.stock[arg.ProductID]
	if !ok || avail < arg.Quantity {
		return sqlc.Inventory{}, pgx.ErrNoRows
	}
	q.stock[arg.ProductID] = avail - arg.Quantity
	return sqlc.Inventory{ProductID: arg.ProductID, TotalStock: q.total[arg.ProductID], AvailableStock: avail - arg.Quantity, Version: 2}, nil
}

func (q *fakeInvQuerier) MarkInventoryDeductionReleased(_ context.Context, idempKey string) (int64, error) {
	if q.deductions[idempKey] != "deducted" {
		return 0, nil
	}
	q.deductions[idempKey] = "released"
	return 1, nil
}

func (q *fakeInvQuerier) ReleaseInventoryStock(_ context.Context, arg sqlc.ReleaseInventoryStockParams) (sqlc.Inventory, error) {
	q.stock[arg.ProductID] += arg.Quantity
	return sqlc.Inventory{ProductID: arg.ProductID, TotalStock: q.total[arg.ProductID], AvailableStock: q.stock[arg.ProductID]}, nil
}

func TestInventoryRPC_DeductIdempotentAndDeadline(t *testing.T) {
	store := newFakeInvStore(1, 5)
	// 使用 grpc/test/bufconn 内存管道：不占用真实 TCP 端口，既验证完整 Protobuf 编解码与拦截器链，又可在沙箱/CI 极速运行
	lis := bufconn.Listen(1024 * 1024)
	defer func() { _ = lis.Close() }()

	gs := grpc.NewServer(grpc.ChainUnaryInterceptor(ServerTracingInterceptor(), ServerRecoveryInterceptor(nil)))
	inventoryv1.RegisterInventoryServiceServer(gs, NewServer(store, nil))
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(ClientTracingInterceptor()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	client := inventoryv1.NewInventoryServiceClient(conn)

	// 1. 首次扣减 3 件 -> 剩 2 件
	r1, err := client.DeductStock(context.Background(), &inventoryv1.DeductStockRequest{
		OrderNo: "FF2-001", ProductId: 1, Quantity: 3, IdempotencyKey: "idem-1",
	})
	if err != nil || r1.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED || r1.GetRemainingStock() != 2 {
		t.Fatalf("unexpected r1: resp=%v err=%v", r1, err)
	}

	// 2. 相同幂等键重试 -> 返回 DUPLICATE，库存依然为 2（绝不重复扣减！）
	r2, err := client.DeductStock(context.Background(), &inventoryv1.DeductStockRequest{
		OrderNo: "FF2-001", ProductId: 1, Quantity: 3, IdempotencyKey: "idem-1",
	})
	if err != nil || r2.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_DUPLICATE_REQUEST || r2.GetRemainingStock() != 2 {
		t.Fatalf("expected idempotent duplicate, got resp=%v err=%v", r2, err)
	}

	// 3. 超出剩余库存扣减 5 件 -> INSUFFICIENT_STOCK，库存保持 2
	r3, err := client.DeductStock(context.Background(), &inventoryv1.DeductStockRequest{
		OrderNo: "FF2-002", ProductId: 1, Quantity: 5, IdempotencyKey: "idem-2",
	})
	if err != nil || r3.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_INSUFFICIENT_STOCK {
		t.Fatalf("expected insufficient stock, got resp=%v err=%v", r3, err)
	}

	// 4. gRPC Context Deadline 级联取消验证（模拟下游耗时 300ms，客户端只给 40ms 超时）
	shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = client.DeductStock(shortCtx, &inventoryv1.DeductStockRequest{
		OrderNo: "FF2-003", ProductId: 1, Quantity: 1, IdempotencyKey: "idem-3", SimulateDelayMs: 300,
	})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}

	// 5. 补偿释放库存（Saga 逆向回补）
	rel, err := client.ReleaseStock(context.Background(), &inventoryv1.ReleaseStockRequest{
		OrderNo: "FF2-001", ProductId: 1, Quantity: 3, IdempotencyKey: "idem-1",
	})
	if err != nil || !rel.GetReleased() || rel.GetRemainingStock() != 5 {
		t.Fatalf("expected stock released to 5, got resp=%v err=%v", rel, err)
	}
}
