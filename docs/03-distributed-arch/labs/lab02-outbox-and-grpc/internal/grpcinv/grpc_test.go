package grpcinv

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/golangExpert/lab02-outbox-and-grpc/gen/inventoryv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startBufconnServer(t *testing.T, inv *InventoryServer) (inventoryv1.InventoryServiceClient, func()) {
	t.Helper()

	const bufSize = 1024 * 1024
	lis := bufconn.Listen(bufSize)

	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(UnaryServerLoggingAndRecoveryInterceptor(quietLogger())),
	)
	inventoryv1.RegisterInventoryServiceServer(srv, inv)

	go func() {
		_ = srv.Serve(lis)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(UnaryClientRequestIDInterceptor(quietLogger())),
	)
	if err != nil {
		srv.Stop()
		t.Fatalf("grpc.NewClient failed: %v", err)
	}

	cleanup := func() {
		_ = conn.Close()
		srv.GracefulStop()
		_ = lis.Close()
	}
	return inventoryv1.NewInventoryServiceClient(conn), cleanup
}

func TestProtobufBinaryEncodingIsCompactAndLossless(t *testing.T) {
	req := &inventoryv1.ReserveStockRequest{
		OrderId:         "ORD-2026-0001",
		SkuId:           "SKU-GPU-4090",
		Quantity:        2,
		IdempotencyKey:  "idem-889900",
		SimulateDelayMs: 150,
	}

	pbBytes, err := proto.Marshal(req)
	if err != nil {
		t.Fatalf("proto.Marshal failed: %v", err)
	}
	jsonBytes, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	t.Logf("Protobuf 二进制大小=%d bytes vs JSON 大小=%d bytes (体积缩小 %.1f%%)",
		len(pbBytes), len(jsonBytes), (1-float64(len(pbBytes))/float64(len(jsonBytes)))*100)

	if len(pbBytes) >= len(jsonBytes) {
		t.Fatalf("expected protobuf (%dB) to be smaller than JSON (%dB)", len(pbBytes), len(jsonBytes))
	}

	var decoded inventoryv1.ReserveStockRequest
	if err := proto.Unmarshal(pbBytes, &decoded); err != nil {
		t.Fatalf("proto.Unmarshal failed: %v", err)
	}
	if !proto.Equal(req, &decoded) {
		t.Fatalf("decoded proto mismatch: want %v, got %v", req, &decoded)
	}
}

func TestUnaryReserveStockIdempotencyAndMetadataPropagation(t *testing.T) {
	inv := NewInventoryServer(map[string]int32{"SKU-1001": 5})
	client, cleanup := startBufconnServer(t, inv)
	defer cleanup()

	ctx := ContextWithRequestID(context.Background(), "req-trace-9527")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	// 1. 首次扣减成功
	resp1, err := client.ReserveStock(ctx, &inventoryv1.ReserveStockRequest{
		OrderId:        "ORD-1",
		SkuId:          "SKU-1001",
		Quantity:       2,
		IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatalf("ReserveStock failed: %v", err)
	}
	if resp1.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_SUCCEEDED || resp1.GetRemainingStock() != 3 {
		t.Fatalf("unexpected resp1: %+v", resp1)
	}
	if gotReqID := inv.LastRequestID(); gotReqID != "req-trace-9527" {
		t.Fatalf("expected metadata x-request-id propagated as req-trace-9527, got %q", gotReqID)
	}

	// 2. 相同幂等键重试 -> 绝不二次扣库存！
	resp2, err := client.ReserveStock(ctx, &inventoryv1.ReserveStockRequest{
		OrderId:        "ORD-1",
		SkuId:          "SKU-1001",
		Quantity:       2,
		IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if resp2.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_DUPLICATE_REQUEST || resp2.GetRemainingStock() != 3 {
		t.Fatalf("expected DUPLICATE_REQUEST with stock=3, got %+v", resp2)
	}

	// 3. 超出剩余库存 -> 返回 INSUFFICIENT_STOCK
	resp3, err := client.ReserveStock(ctx, &inventoryv1.ReserveStockRequest{
		OrderId:        "ORD-2",
		SkuId:          "SKU-1001",
		Quantity:       10,
		IdempotencyKey: "idem-2",
	})
	if err != nil {
		t.Fatalf("insufficient stock call failed: %v", err)
	}
	if resp3.GetStatus() != inventoryv1.DeductStatus_DEDUCT_STATUS_INSUFFICIENT_STOCK {
		t.Fatalf("expected INSUFFICIENT_STOCK, got %+v", resp3)
	}
}

func TestContextDeadlinePropagationAndCascadingCancellation(t *testing.T) {
	inv := NewInventoryServer(map[string]int32{"SKU-SLOW": 10})
	client, cleanup := startBufconnServer(t, inv)
	defer cleanup()

	// 模拟真实微服务链：Gateway 总预算 140ms -> OrderService 自己先消耗 40ms -> 再用同一个 ctx 调 InventoryService (慢查询 600ms)
	// gRPC 会自动将剩余约 100ms 写入 HTTP/2 header "grpc-timeout" 传给下游，
	// 并在 100ms 耗尽瞬间向服务端发取消信号，服务端立刻中止慢操作（而非白等 600ms）！
	gatewayCtx, cancel := context.WithTimeout(context.Background(), 140*time.Millisecond)
	defer cancel()

	// 模拟中间层 OrderService 消耗了 40ms
	time.Sleep(40 * time.Millisecond)

	start := time.Now()
	_, err := client.ReserveStock(gatewayCtx, &inventoryv1.ReserveStockRequest{
		OrderId:         "ORD-SLOW-1",
		SkuId:           "SKU-SLOW",
		Quantity:        1,
		IdempotencyKey:  "idem-slow-1",
		SimulateDelayMs: 600,
	})
	elapsed := time.Since(start)

	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("expected codes.DeadlineExceeded, got %v (err=%v)", status.Code(err), err)
	}
	if elapsed > 350*time.Millisecond {
		t.Fatalf("expected fast abort around ~100ms, took %v", elapsed)
	}

	// 等待极短窗口确保服务端 goroutine 已记录中止计数
	deadlineWait := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadlineWait) && inv.AbortedOnCancelCount() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if inv.AbortedOnCancelCount() != 1 {
		t.Fatalf("expected InventoryServer to abort work immediately on ctx.Done(), aborted=%d",
			inv.AbortedOnCancelCount())
	}

	// 验证被取消的请求绝对没有误扣库存
	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), time.Second)
	defer verifyCancel()
	resp, err := client.ReserveStock(verifyCtx, &inventoryv1.ReserveStockRequest{
		OrderId:        "ORD-VERIFY",
		SkuId:          "SKU-SLOW",
		Quantity:       1,
		IdempotencyKey: "idem-verify",
	})
	if err != nil || resp.GetRemainingStock() != 9 {
		t.Fatalf("expected stock untouched before verify (remaining=9), got resp=%+v err=%v", resp, err)
	}
}

func TestServerStreamingWatchStock(t *testing.T) {
	inv := NewInventoryServer(map[string]int32{"SKU-STREAM": 10})
	client, cleanup := startBufconnServer(t, inv)
	defer cleanup()

	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream, err := client.WatchStock(streamCtx, &inventoryv1.WatchStockRequest{SkuId: "SKU-STREAM"})
	if err != nil {
		t.Fatalf("WatchStock failed: %v", err)
	}

	// 1. 收到初始快照 (remaining=10)
	first, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv initial snapshot failed: %v", err)
	}
	if first.GetRemainingStock() != 10 || first.GetReason() != "initial_snapshot" {
		t.Fatalf("unexpected initial snapshot: %+v", first)
	}

	// 2. 触发一次 Unary 扣减，流订阅端应实时收到推送 (remaining=7)
	_, err = client.ReserveStock(context.Background(), &inventoryv1.ReserveStockRequest{
		OrderId:        "ORD-S1",
		SkuId:          "SKU-STREAM",
		Quantity:       3,
		IdempotencyKey: "idem-s1",
	})
	if err != nil {
		t.Fatalf("ReserveStock failed: %v", err)
	}

	second, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv update failed: %v", err)
	}
	if second.GetRemainingStock() != 7 {
		t.Fatalf("expected remaining_stock=7, got %d", second.GetRemainingStock())
	}

	// 3. 客户端主动取消流订阅 -> 服务端自动退出并清理订阅通道
	cancel()
	_, err = stream.Recv()
	if status.Code(err) != codes.Canceled {
		t.Fatalf("expected codes.Canceled after client cancel, got %v", status.Code(err))
	}
}

func TestServerInterceptorRecoversPanic(t *testing.T) {
	inv := NewInventoryServer(map[string]int32{"SKU-BOOM": 5})
	inv.SetPanicOnSKU("SKU-BOOM")
	client, cleanup := startBufconnServer(t, inv)
	defer cleanup()

	_, err := client.ReserveStock(context.Background(), &inventoryv1.ReserveStockRequest{
		OrderId:  "ORD-BOOM",
		SkuId:    "SKU-BOOM",
		Quantity: 1,
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("expected codes.Internal from recovery interceptor, got %v", status.Code(err))
	}
}
