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

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v2/internal/auth"
	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/config"
	"example.com/flashflow-v2/internal/db"
	"example.com/flashflow-v2/internal/metrics"
	"example.com/flashflow-v2/internal/repository/pg"
	"example.com/flashflow-v2/internal/resilience"
	"example.com/flashflow-v2/internal/service"
	"example.com/flashflow-v2/internal/telemetry"
	"example.com/flashflow-v2/internal/transport/httpapi"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load("flashflow-order-api")
	if err != nil {
		logger.Error("load config failed", "err", err)
		os.Exit(1)
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracer, err := telemetry.InitTracer(rootCtx, cfg.ServiceName, cfg.OTLPEndpoint, cfg.TracingEnabled, logger)
	if err != nil {
		logger.Warn("otel tracer init failed, continuing with local noop", "err", err)
	} else {
		defer func() {
			flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = shutdownTracer(flushCtx)
		}()
	}

	pool, err := db.NewPool(rootCtx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns, cfg.DBMaxConnIdle)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(rootCtx, pool); err != nil {
		logger.Error("apply v2 migrations failed", "err", err)
		os.Exit(1)
	}
	if err := db.SeedDemoData(rootCtx, pool, auth.HashPassword); err != nil {
		logger.Error("seed demo data failed", "err", err)
		os.Exit(1)
	}

	redisClient := redis.NewClient(&redis.Options{
		Addr:         cfg.RedisAddr,
		Password:     cfg.RedisPassword,
		DB:           cfg.RedisDB,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  1 * time.Second,
		WriteTimeout: 1 * time.Second,
		PoolSize:     64,
	})
	defer func() { _ = redisClient.Close() }()

	pingCtx, pingCancel := context.WithTimeout(rootCtx, 3*time.Second)
	if err := redisClient.Ping(pingCtx).Err(); err != nil {
		pingCancel()
		logger.Error("connect redis failed", "addr", cfg.RedisAddr, "err", err)
		os.Exit(1)
	}
	pingCancel()

	// 手动依赖注入（Composition Root）
	m := metrics.New(pool)
	store := pg.NewStore(pool, cfg.DBQueryTimeout)
	tokenStore := auth.NewRedisTokenStore(redisClient)
	tokenMgr, err := auth.NewManager(cfg.JWTSecret, cfg.AccessTokenTTL, cfg.RefreshTokenTTL, tokenStore)
	if err != nil {
		logger.Error("init jwt manager failed", "err", err)
		os.Exit(1)
	}

	prodCache := cache.NewProductCache(redisClient, cfg.ProductCacheTTL, cfg.NullCacheTTL)
	seckillStock := cache.NewRedisSeckillStock(redisClient, 24*time.Hour)
	seckillLimiter := resilience.NewTokenBucketLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst)

	authSvc := service.NewAuthService(store, tokenMgr)
	prodSvc := service.NewProductService(store, prodCache, seckillStock, m, logger)
	orderSvc := service.NewOrderService(store, prodSvc, seckillStock, cfg.OrderCreatedTopic, m, logger)

	// 后台周期采集 Outbox 待发积压指标，驱动 Grafana 面板实时可视化
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				qCtx, cancel := context.WithTimeout(rootCtx, 1*time.Second)
				n, qErr := store.Queries().CountAllPendingOutbox(qCtx)
				cancel()
				if qErr == nil {
					m.SetOutboxPending(float64(n))
				}
			}
		}
	}()

	router := httpapi.NewRouter(httpapi.RouterDeps{
		Logger:         logger,
		Metrics:        m,
		TokenManager:   tokenMgr,
		SeckillLimiter: seckillLimiter,
		AuthUseCase:    authSvc,
		ProductUseCase: prodSvc,
		OrderUseCase:   orderSvc,
		CORSOrigins:    cfg.CORSOrigins,
		ReadyCheck: func(ctx context.Context) error {
			if err := pool.Ping(ctx); err != nil {
				return err
			}
			return redisClient.Ping(ctx).Err()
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
		logger.Info("flashflow-v2 order-api listening",
			"addr", cfg.HTTPAddr,
			"db_max_conns", cfg.DBMaxConns,
			"rate_limit_rps", cfg.RateLimitRPS,
			"rate_limit_burst", cfg.RateLimitBurst,
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-rootCtx.Done():
		logger.Info("shutdown signal received, draining order-api...")
	case err := <-errCh:
		logger.Error("order-api server error", "err", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
	logger.Info("flashflow-v2 order-api stopped cleanly")
}
