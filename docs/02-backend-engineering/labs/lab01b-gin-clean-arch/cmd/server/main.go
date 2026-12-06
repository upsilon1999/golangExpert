package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/lab01b-gin-clean-arch/internal/config"
	"example.com/lab01b-gin-clean-arch/internal/repository/memory"
	"example.com/lab01b-gin-clean-arch/internal/service"
	"example.com/lab01b-gin-clean-arch/internal/transport/httpapi"
)

func main() {
	// 1. 加载并校验配置（Fail-Fast）
	cfg, err := config.LoadFromEnv()
	if err != nil {
		slog.Error("invalid_config", slog.String("error", err.Error()))
		os.Exit(1)
	}

	// 2. 初始化结构化日志 log/slog（开发环境文本易读，生产环境 JSON 易入日志系统）
	logger := newLogger(cfg)

	// 3. Composition Root（组装根）：显式手动依赖注入（Manual DI）
	// 仔细观察组装顺序：从最底层基础设施 -> 业务服务 -> HTTP 适配层 -> 路由
	// 没有任何反射魔法、没有任何隐藏的全局变量，依赖拓扑一眼看穿！
	productRepo := memory.NewProductRepo()
	productSvc := service.NewProductService(productRepo)
	productHandler := httpapi.NewProductHandler(productSvc)

	engine := httpapi.NewRouter(httpapi.RouterDeps{
		Logger:         logger,
		ProductHandler: productHandler,
		AdminAPIKey:    os.Getenv("ADMIN_API_KEY"),
		ProductionMode: cfg.AppEnv == "prod",
	})

	// 4. 关键桥梁：*gin.Engine 实现了标准库 http.Handler 接口！
	// 因此我们在 01 篇学过的所有 http.Server 超时防护与优雅停机，在这里 100% 原封不动复用！
	// 生产铁律：绝不直接调用 engine.Run(":8080")，因为它无法配置超时和优雅停机！
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           engine,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("gin_server_started",
			slog.String("addr", cfg.HTTPAddr),
			slog.String("env", cfg.AppEnv),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("gin_server_failed", slog.String("error", err.Error()))
			stop()
		}
	}()

	<-sigCtx.Done()
	logger.Info("gin_graceful_shutdown_started", slog.Duration("timeout", cfg.ShutdownTimeout))

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("gin_shutdown_error", slog.String("error", err.Error()))
		_ = srv.Close()
		os.Exit(1)
	}
	logger.Info("gin_server_stopped_cleanly")
}

func newLogger(cfg config.Config) *slog.Logger {
	var level slog.Level
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}
	if cfg.AppEnv == "prod" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
