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

	"github.com/golangExpert/aethergate/internal/billing"
	"github.com/golangExpert/aethergate/internal/config"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/ratelimit"
	"github.com/golangExpert/aethergate/internal/repository/gormrepo"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
	httptransport "github.com/golangExpert/aethergate/internal/transport/http"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadServerConfig()
	if err != nil {
		log.Error("failed to load server config", "err", err)
		os.Exit(1)
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. 初始化可观测性（Prometheus 独立 Registry + 可选 OpenTelemetry Tracer）
	metrics := telemetry.NewMetrics()
	shutdownOTel := telemetry.InitTracer(rootCtx, "aethergate-server", cfg.OTLPEndpoint, cfg.EnableOTel, log)

	// 2. 初始化持久层与限流器（默认 postgres+redis 生产模式，也支持 memory 零外设演练模式）
	var (
		tenantRepo domain.TenantRepository
		usageRepo  domain.UsageRepository
		limiter    domain.QuotaLimiter
		gormDB     *gorm.DB
		redisCli   *redis.Client
		readyCheck func(ctx context.Context) error
	)

	switch cfg.StoreMode {
	case "postgres":
		db, err := gormrepo.OpenDB(rootCtx, cfg.PostgresDSN, log)
		if err != nil {
			log.Error("failed to connect PostgreSQL (请确认已执行 docker compose --profile core up -d，或设置 AETHERGATE_STORE_MODE=memory)", "err", err)
			os.Exit(1)
		}
		gormDB = db

		if err := gormrepo.RunMigrations(rootCtx, db); err != nil {
			log.Error("failed to run SQL migrations", "err", err)
			os.Exit(1)
		}
		if err := gormrepo.SeedDemoKeys(rootCtx, db); err != nil {
			log.Error("failed to seed demo API keys", "err", err)
			os.Exit(1)
		}

		rdb := redis.NewClient(&redis.Options{
			Addr:         cfg.RedisAddr,
			Password:     cfg.RedisPassword,
			DB:           cfg.RedisDB,
			DialTimeout:  3 * time.Second,
			ReadTimeout:  2 * time.Second,
			WriteTimeout: 2 * time.Second,
		})
		pingCtx, pingCancel := context.WithTimeout(rootCtx, 3*time.Second)
		if err := rdb.Ping(pingCtx).Err(); err != nil {
			pingCancel()
			log.Error("failed to connect Redis (请确认 Redis :6379 已启动)", "addr", cfg.RedisAddr, "err", err)
			os.Exit(1)
		}
		pingCancel()
		redisCli = rdb

		tenantRepo = gormrepo.NewTenantRepo(db)
		usageRepo = gormrepo.NewUsageRepo(db)
		limiter = ratelimit.NewRedisLimiter(rdb, "aethergate:rl")

		readyCheck = func(ctx context.Context) error {
			sqlDB, err := db.DB()
			if err != nil {
				return err
			}
			if err := sqlDB.PingContext(ctx); err != nil {
				return fmt.Errorf("postgres not ready: %w", err)
			}
			if err := rdb.Ping(ctx).Err(); err != nil {
				return fmt.Errorf("redis not ready: %w", err)
			}
			return nil
		}
		log.Info("storage initialized in production postgres+redis mode", "redis", cfg.RedisAddr)

	case "memory":
		mem := memrepo.NewStore()
		tenantRepo = mem
		usageRepo = mem
		limiter = ratelimit.NewMemoryLimiter()
		log.Warn("storage initialized in zero-docker MEMORY mode (仅限本地演练，重启后账单不持久化)")

	default:
		log.Error("unsupported AETHERGATE_STORE_MODE (expected postgres or memory)", "mode", cfg.StoreMode)
		os.Exit(1)
	}

	// 3. 装配异步非阻塞计费账本、多上游路由器与流式网关引擎
	ledger := billing.NewAsyncLedger(
		usageRepo,
		metrics,
		log,
		cfg.BillingBufSize,
		cfg.BillingBatchSize,
		cfg.BillingFlushInt,
	)

	weightedRouter := gateway.NewWeightedRouter(cfg.Providers)
	engine := gateway.NewEngine(weightedRouter, limiter, ledger, metrics, log, gateway.EngineConfig{
		DefaultMaxTokens: cfg.DefaultMaxTokens,
		ChunkIdleTimeout: cfg.ChunkIdleTimeout,
	})

	ginEngine := httptransport.NewRouter(httptransport.RouterDeps{
		TenantRepo: tenantRepo,
		UsageRepo:  usageRepo,
		Engine:     engine,
		Metrics:    metrics,
		Logger:     log,
		AdminKey:   cfg.AdminKey,
		StoreMode:  cfg.StoreMode,
		ReadyCheck: readyCheck,
	})

	// 4. 启动 HTTP 服务：注意 WriteTimeout 必须为 0（SSE 长流不可被全局固定写超时截断，
	//    单帧写超时已在 proxy.go 中通过 http.ResponseController 动态控制！）
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           ginEngine,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		providerNames := make([]string, 0, len(cfg.Providers))
		for _, p := range cfg.Providers {
			providerNames = append(providerNames, fmt.Sprintf("%s(p%d,w%d)->%s", p.Name, p.Priority, p.Weight, p.BaseURL))
		}
		log.Info("AetherGate LLM Gateway started",
			"addr", cfg.ListenAddr,
			"store_mode", cfg.StoreMode,
			"providers", providerNames,
			"demo_standard_key", gormrepo.DemoStandardAPIKey,
			"demo_tight_key", gormrepo.DemoTightAPIKey,
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server error", "err", err)
			os.Exit(1)
		}
	}()

	// 5. 严格按生产顺序执行优雅停机：
	//    第一步：httpSrv.Shutdown() 等待在途 SSE 流结束并完成最后一笔 ledger.Enqueue()
	//    第二步：ledger.Close() 关闭通道并把缓冲区内所有剩余账单刷盘入库（零丢账）
	//    第三步：释放 Redis / PostgreSQL / OTel 资源
	<-rootCtx.Done()
	log.Info("shutdown signal received, draining in-flight HTTP/SSE requests...")

	httpCtx, httpCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := httpSrv.Shutdown(httpCtx); err != nil {
		log.Warn("http server graceful shutdown warning", "err", err)
	}
	httpCancel()

	log.Info("draining async billing ledger...")
	billCtx, billCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := ledger.Close(billCtx); err != nil {
		log.Warn("billing ledger drain warning", "err", err)
	}
	billCancel()

	if redisCli != nil {
		_ = redisCli.Close()
	}
	if gormDB != nil {
		if sqlDB, err := gormDB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	otelCtx, otelCancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = shutdownOTel(otelCtx)
	otelCancel()

	log.Info("AetherGate exited cleanly", "billing_flushed", ledger.FlushedCount(), "billing_dropped", ledger.DroppedCount())
}
