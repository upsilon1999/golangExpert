package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/golangExpert/aethergate/internal/mockllm"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	addr := os.Getenv("MOCKLLM_ADDR")
	if addr == "" {
		addr = ":8084" // 严格对齐 docs/design/03-infra-and-docker-design.md
	}

	srv := mockllm.NewServer()
	if ms, err := strconv.Atoi(os.Getenv("MOCKLLM_CHUNK_DELAY_MS")); err == nil && ms >= 0 {
		cfg := srv.GetConfig()
		cfg.ChunkDelayMs = ms
		srv.SetConfig(cfg)
	}

	// 注意：作为 SSE 流式上游服务，WriteTimeout 必须为 0（不可设短死超时截断长流！）
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("AetherGate Mock LLM Server started",
			"addr", addr,
			"primary_endpoint", "http://127.0.0.1"+addr+"/primary/v1/chat/completions",
			"backup_endpoint", "http://127.0.0.1"+addr+"/backup/v1/chat/completions",
			"stats_endpoint", "http://127.0.0.1"+addr+"/mock/stats",
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("mockllm server error", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutting down mockllm server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Info("mockllm server exited cleanly")
}
