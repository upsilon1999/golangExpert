package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/golangExpert/lab02-outbox-and-grpc/gen/inventoryv1"
	"github.com/golangExpert/lab02-outbox-and-grpc/internal/grpcinv"
	"google.golang.org/grpc"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:50051", "gRPC 教学服务监听地址（FlashFlow V2 项目中为 :9091）")
	stock := flag.Int("stock", 20, "SKU-1001 初始库存")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	lis, err := net.Listen("tcp", *addr)
	if err != nil {
		logger.Error("failed to listen", "addr", *addr, "err", err)
		os.Exit(1)
	}

	invServer := grpcinv.NewInventoryServer(map[string]int32{
		"SKU-1001": int32(*stock),
		"SKU-4090": 5,
	})

	grpcServer := grpc.NewServer(
		grpc.ChainUnaryInterceptor(grpcinv.UnaryServerLoggingAndRecoveryInterceptor(logger)),
	)
	inventoryv1.RegisterInventoryServiceServer(grpcServer, invServer)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigCh
		logger.Info("received shutdown signal, draining in-flight gRPC calls",
			"signal", sig.String(),
			"aborted_on_cancel_total", invServer.AbortedOnCancelCount(),
		)
		grpcServer.GracefulStop()
	}()

	fmt.Printf("Inventory gRPC Server 已启动，监听 %s（SKU-1001 初始库存=%d），按 Ctrl+C 优雅退出...\n", *addr, *stock)
	if err := grpcServer.Serve(lis); err != nil {
		logger.Error("grpc serve exited with error", "err", err)
		os.Exit(1)
	}
}
