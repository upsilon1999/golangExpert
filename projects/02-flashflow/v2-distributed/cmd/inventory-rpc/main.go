package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/config"
	"example.com/flashflow-v2/internal/db"
	"example.com/flashflow-v2/internal/inventoryrpc"
	"example.com/flashflow-v2/internal/repository/pg"
	"example.com/flashflow-v2/internal/telemetry"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load("flashflow-inventory-rpc")
	if err != nil {
		logger.Error("load config failed", "err", err)
		os.Exit(1)
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracer, err := telemetry.InitTracer(rootCtx, cfg.ServiceName, cfg.OTLPEndpoint, cfg.TracingEnabled, logger)
	if err != nil {
		logger.Warn("otel tracer init failed", "err", err)
	} else {
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownTracer(flushCtx)
		}()
	}

	pool, err := db.NewPool(rootCtx, cfg.DatabaseURL, 10, 2, cfg.DBMaxConnIdle)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(rootCtx, pool); err != nil {
		logger.Error("apply v2 migrations failed", "err", err)
		os.Exit(1)
	}

	lis, err := net.Listen("tcp", cfg.InventoryRPCAddr)
	if err != nil {
		logger.Error("listen tcp failed", "addr", cfg.InventoryRPCAddr, "err", err)
		os.Exit(1)
	}

	grpcServer := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			inventoryrpc.ServerTracingInterceptor(),
			inventoryrpc.ServerRecoveryInterceptor(logger),
			inventoryrpc.ServerLoggingInterceptor(logger),
		),
	)
	invSrv := inventoryrpc.NewServer(pg.NewStore(pool, cfg.DBQueryTimeout), logger)
	inventoryv1.RegisterInventoryServiceServer(grpcServer, invSrv)

	errCh := make(chan error, 1)
	go func() {
		logger.Info("flashflow-v2 inventory-rpc listening", "addr", cfg.InventoryRPCAddr)
		if err := grpcServer.Serve(lis); err != nil {
			errCh <- err
		}
	}()

	select {
	case <-rootCtx.Done():
		logger.Info("shutdown signal received, gracefully stopping inventory-rpc...")
	case err := <-errCh:
		logger.Error("inventory-rpc serve error", "err", err)
	}

	done := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(cfg.ShutdownTimeout):
		logger.Warn("graceful stop timed out, forcing stop")
		grpcServer.Stop()
	}
	logger.Info("flashflow-v2 inventory-rpc stopped cleanly")
}
