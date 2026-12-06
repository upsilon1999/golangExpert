package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg := DefaultServerConfig()
	if addr := os.Getenv("LAB01_ADDR"); addr != "" {
		cfg.Addr = addr
	}

	store := NewItemStore()
	handler := NewHandler(store, logger, cfg.RequestTimeout)
	srv := NewHTTPServer(cfg, handler)

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		logger.Error("failed_to_listen", slog.String("addr", cfg.Addr), slog.String("error", err.Error()))
		os.Exit(1)
	}

	// 监听操作系统中断信号：
	// - os.Interrupt (SIGINT): Windows/Linux 终端按下 Ctrl+C
	// - syscall.SIGTERM: Docker stop / Kubernetes 滚动更新发送的优雅停机信号
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := ServeWithGracefulShutdown(sigCtx, ln, srv, cfg.ShutdownTimeout, logger); err != nil {
		logger.Error("server_exited_with_error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}
