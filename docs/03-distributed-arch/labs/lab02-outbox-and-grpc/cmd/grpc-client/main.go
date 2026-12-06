package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/golangExpert/lab02-outbox-and-grpc/gen/inventoryv1"
	"github.com/golangExpert/lab02-outbox-and-grpc/internal/grpcinv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:50051", "Inventory gRPC 服务端地址")
	mode := flag.String("mode", "reserve", "演示模式：reserve | timeout | watch")
	sku := flag.String("sku", "SKU-1001", "商品 SKU")
	orderID := flag.String("order", "ORD-1001", "订单号")
	qty := flag.Int("qty", 1, "扣减数量")
	timeout := flag.Duration("timeout", 2*time.Second, "客户端 Context 总超时预算")
	slowMs := flag.Int("slow", 0, "通知服务端模拟慢 SQL 耗时（毫秒）")
	reqID := flag.String("req-id", "trace-req-001", "通过 gRPC Metadata 透传的 x-request-id")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// 生产铁律：一个目标微服务的 ClientConn 在进程内全局复用（底层 HTTP/2 多路复用），严禁每次请求重新 Dial！
	conn, err := grpc.NewClient(
		*addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(grpcinv.UnaryClientRequestIDInterceptor(logger)),
	)
	if err != nil {
		logger.Error("create grpc client failed", "err", err)
		os.Exit(1)
	}
	defer func() { _ = conn.Close() }()

	client := inventoryv1.NewInventoryServiceClient(conn)

	switch *mode {
	case "reserve":
		ctx, cancel := context.WithTimeout(grpcinv.ContextWithRequestID(context.Background(), *reqID), *timeout)
		defer cancel()

		resp, err := client.ReserveStock(ctx, &inventoryv1.ReserveStockRequest{
			OrderId:         *orderID,
			SkuId:           *sku,
			Quantity:        int32(*qty),
			IdempotencyKey:  "idem-" + *orderID,
			SimulateDelayMs: int32(*slowMs),
		})
		if err != nil {
			st, _ := status.FromError(err)
			fmt.Printf("❌ RPC 失败: code=%s message=%s\n", st.Code(), st.Message())
			os.Exit(1)
		}
		fmt.Printf("✅ RPC 成功: status=%s remaining_stock=%d msg=%q\n",
			resp.GetStatus().String(), resp.GetRemainingStock(), resp.GetMessage())

	case "timeout":
		// 模拟 Gateway -> OrderService(40ms) -> InventoryService(800ms慢查询)，总预算只有 150ms
		totalBudget := 150 * time.Millisecond
		if *timeout != 2*time.Second {
			totalBudget = *timeout
		}
		slow := 800
		if *slowMs > 0 {
			slow = *slowMs
		}

		ctx, cancel := context.WithTimeout(grpcinv.ContextWithRequestID(context.Background(), *reqID), totalBudget)
		defer cancel()

		fmt.Printf("[Gateway] 总超时预算=%v，中间层先消耗 40ms 后调用 Inventory(模拟耗时 %dms)...\n", totalBudget, slow)
		time.Sleep(40 * time.Millisecond)

		start := time.Now()
		_, err := client.ReserveStock(ctx, &inventoryv1.ReserveStockRequest{
			OrderId:         *orderID,
			SkuId:           *sku,
			Quantity:        int32(*qty),
			IdempotencyKey:  "idem-timeout-" + *orderID,
			SimulateDelayMs: int32(slow),
		})
		st, _ := status.FromError(err)
		if st.Code() != codes.DeadlineExceeded {
			fmt.Printf("❌ 未触发预期的 DeadlineExceeded（请确认 grpc-server 已启动）：code=%s | message=%s\n",
				st.Code(), st.Message())
			os.Exit(1)
		}
		fmt.Printf("⚡ 级联取消触发！实际等待=%v（远小于慢查询 %dms）| code=%s | message=%s\n",
			time.Since(start).Round(time.Millisecond), slow, st.Code(), st.Message())
		fmt.Println("👉 请立刻查看 grpc-server 终端日志：remaining_deadline_ms 约为 ~110ms 且服务端已在超时瞬间中止慢操作！")

	case "watch":
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		stream, err := client.WatchStock(ctx, &inventoryv1.WatchStockRequest{SkuId: *sku})
		if err != nil {
			logger.Error("watch stock failed", "err", err)
			os.Exit(1)
		}
		fmt.Printf("📡 已订阅 %s 实时库存流（30 秒后自动结束，请在另一终端运行 -mode reserve 触发扣减）...\n", *sku)
		for {
			evt, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				fmt.Println("流已正常结束")
				return
			}
			if err != nil {
				fmt.Printf("流结束: code=%s (%v)\n", status.Code(err), err)
				return
			}
			fmt.Printf("  [StockEvent] sku=%s remaining=%d reason=%q ts=%d\n",
				evt.GetSkuId(), evt.GetRemainingStock(), evt.GetReason(), evt.GetTimestampUnixMs())
		}

	default:
		fmt.Printf("未知模式 %q，可选值：reserve | timeout | watch\n", *mode)
		os.Exit(1)
	}
}
