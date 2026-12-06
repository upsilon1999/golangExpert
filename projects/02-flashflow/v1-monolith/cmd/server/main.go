package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/cache"
	"example.com/flashflow-v1/internal/config"
	"example.com/flashflow-v1/internal/db"
	"example.com/flashflow-v1/internal/metrics"
	"example.com/flashflow-v1/internal/repository/pg"
	"example.com/flashflow-v1/internal/service"
	"example.com/flashflow-v1/internal/transport/httpapi"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	if err := run(logger); err != nil {
		logger.Error("flashflow_v1_fatal", "err", err)
		os.Exit(1)
	}
}

// run 作为 Composition Root（唯一组装全部依赖的入口）：
// 严格执行手动依赖注入 + 启动前依赖探活 + OS 信号优雅停机（先停接收 -> 排空在途请求 -> 关闭连接池）。
func run(logger *slog.Logger) error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. 初始化 PostgreSQL 16 连接池 + 嵌入建表迁移 + 幂等演示数据 Seed
	pool, err := db.NewPool(ctx, db.PoolConfig{
		DSN:             cfg.DatabaseURL,
		MaxConns:        cfg.DBMaxConns,
		MinConns:        cfg.DBMinConns,
		MaxConnLifetime: 30 * time.Minute,
		MaxConnIdleTime: 5 * time.Minute,
		ConnectTimeout:  5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("init postgresql pool: %w", err)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(ctx, pool); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	if err := db.SeedDemoData(ctx, pool, auth.HashPassword); err != nil {
		return fmt.Errorf("seed demo data: %w", err)
	}

	// 2. 初始化 Redis 7 客户端（承载商品 Cache-Aside 缓存与 JWT Refresh 白名单 / Access 黑名单）
	redisClient := redis.NewClient(&redis.Options{
		Addr:         cfg.RedisAddr,
		Password:     cfg.RedisPassword,
		DB:           cfg.RedisDB,
		DialTimeout:  3 * time.Second,
		ReadTimeout:  2 * time.Second,
		WriteTimeout: 2 * time.Second,
		PoolSize:     32,
	})
	defer func() {
		_ = redisClient.Close()
	}()

	pingCtx, cancelPing := context.WithTimeout(ctx, 3*time.Second)
	if err := redisClient.Ping(pingCtx).Err(); err != nil {
		cancelPing()
		return fmt.Errorf("ping redis (%s): %w", cfg.RedisAddr, err)
	}
	cancelPing()

	// 3. 组装可观测性、安全认证、缓存、仓储与业务服务（严格单向依赖，零全局隐藏状态）
	promMetrics := metrics.New(pool)
	tokenStore := auth.NewRedisTokenStore(redisClient)
	tokenMgr, err := auth.NewManager(cfg.JWTSecret, cfg.AccessTTL, cfg.RefreshTTL, tokenStore)
	if err != nil {
		return fmt.Errorf("init jwt manager: %w", err)
	}

	pgStore := pg.NewStore(pool)
	productCache := cache.NewProductCache(redisClient, cfg.ProductCacheTT, cfg.NullCacheTTL)

	authSvc := service.NewAuthService(pgStore.Queries(), tokenMgr)
	productSvc := service.NewProductService(pgStore, productCache, promMetrics, logger)
	orderSvc := service.NewOrderService(pgStore, productCache, promMetrics, logger, service.OrderServiceOptions{
		AllowLabModes: cfg.AllowLabModes,
		DefaultTxWork: cfg.SimulatedTxWork,
		QueryTimeout:  cfg.DBAcquireLimit,
	})

	// 4. 组装 Gin Router 与生产级超时保护的 http.Server
	router := httpapi.NewRouter(httpapi.RouterDeps{
		Logger:         logger,
		Metrics:        promMetrics,
		TokenManager:   tokenMgr,
		AuthUseCase:    authSvc,
		ProductUseCase: productSvc,
		OrderUseCase:   orderSvc,
		CORSOrigins:    cfg.CORSOrigins,
		ReadyCheck: func(checkCtx context.Context) error {
			if err := pool.Ping(checkCtx); err != nil {
				return fmt.Errorf("postgres unavailable: %w", err)
			}
			if err := redisClient.Ping(checkCtx).Err(); err != nil {
				return fmt.Errorf("redis unavailable: %w", err)
			}
			return nil
		},
	})

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("flashflow_v1_started",
			"addr", cfg.HTTPAddr,
			"env", cfg.AppEnv,
			"db_max_conns", cfg.DBMaxConns,
			"db_query_timeout", cfg.DBAcquireLimit.String(),
			"allow_lab_modes", cfg.AllowLabModes,
			"simulated_tx_work_ms", cfg.SimulatedTxWork.Milliseconds(),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server listen failed: %w", err)
	case <-ctx.Done():
		logger.Info("flashflow_v1_graceful_shutdown_started")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown failed: %w", err)
	}

	logger.Info("flashflow_v1_stopped_cleanly")
	return nil
}
