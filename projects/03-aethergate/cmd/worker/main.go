package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/golangExpert/aethergate/internal/agent"
	"github.com/golangExpert/aethergate/internal/config"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/queue"
	"github.com/golangExpert/aethergate/internal/rag"
	"github.com/golangExpert/aethergate/internal/repository/gormrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadServerConfig()
	if err != nil {
		log.Error("failed to load worker config", "err", err)
		os.Exit(1)
	}

	workerID := os.Getenv("AETHERGATE_WORKER_ID")
	if workerID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "local"
		}
		workerID = fmt.Sprintf("worker-%s-%s", host, uuid.NewString()[:6])
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	metrics := telemetry.NewMetrics()
	shutdownOTel := telemetry.InitTracer(rootCtx, "aethergate-worker", cfg.OTLPEndpoint, cfg.EnableOTel, log)

	// 1. 连接 PostgreSQL 16 (pgvector) 并确保幂等 SQL 迁移已就绪
	db, err := gormrepo.OpenDB(rootCtx, cfg.PostgresDSN, log)
	if err != nil {
		log.Error("worker failed to connect PostgreSQL", "err", err)
		os.Exit(1)
	}
	if err := gormrepo.RunMigrations(rootCtx, db); err != nil {
		log.Error("worker failed to run SQL migrations", "err", err)
		os.Exit(1)
	}

	// 2. 连接 Redis 7（Streams 作业队列 + Pub/Sub 实时进度通知）
	rdb := redis.NewClient(&redis.Options{
		Addr:         cfg.RedisAddr,
		Password:     cfg.RedisPassword,
		DB:           cfg.RedisDB,
		DialTimeout:  3 * time.Second,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 3 * time.Second,
	})
	pingCtx, pingCancel := context.WithTimeout(rootCtx, 3*time.Second)
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		pingCancel()
		log.Error("worker failed to connect Redis", "addr", cfg.RedisAddr, "err", err)
		os.Exit(1)
	}
	pingCancel()

	// 3. 装配仓储、Redis Streams 队列、RAG 入库流水线与 Agent 状态机执行引擎
	ragRepo := gormrepo.NewRAGRepo(db)
	agentRepo := gormrepo.NewAgentRepo(db)
	usageRepo := gormrepo.NewUsageRepo(db)

	rsQueue := queue.NewRedisStreamQueue(rdb, "aethergate:q", metrics, log)
	if err := rsQueue.EnsureGroups(rootCtx); err != nil {
		log.Error("worker failed to ensure Redis Stream consumer groups", "err", err)
		os.Exit(1)
	}
	notifier := queue.NewRedisProgressNotifier(rdb, "aethergate:agent:events")

	weightedRouter := gateway.NewWeightedRouter(cfg.Providers)
	upstreamClient := gateway.NewUpstreamClient(weightedRouter)
	embedder := rag.NewGatewayEmbedder(upstreamClient, cfg.EmbeddingModel, rag.DefaultEmbeddingDim)
	ragSvc := rag.NewService(ragRepo, rsQueue, embedder, metrics, log)

	toolReg := agent.NewRegistry(metrics)
	toolReg.Register(agent.NewKnowledgeSearchTool(ragSvc))
	toolReg.Register(agent.NewCalculatorTool())
	toolReg.Register(agent.NewTenantUsageTool(usageRepo))
	toolReg.Register(agent.NewCreateSupportTicketTool(agentRepo))

	agentEngine := agent.NewEngine(
		agentRepo,
		rsQueue,
		notifier,
		upstreamClient,
		toolReg,
		metrics,
		log,
		agent.EngineConfig{
			WorkerID: workerID,
			LeaseTTL: 30 * time.Second,
		},
	)

	// 4. 启动 Worker 轻量健康探针与 /metrics 端点（默认 :8086）
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","service":"aethergate-worker","worker_id":%q}`, workerID)
	})
	mux.Handle("/metrics", promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}))

	healthSrv := &http.Server{
		Addr:              cfg.WorkerAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := healthSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Warn("worker health server exited", "err", err)
		}
	}()

	// 5. 启动后台租约过期巡检协程（自动捞回因 OOMKill/断电卡死的孤儿 Agent Run 实现断点续跑）
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				if n, err := agentEngine.RecoverExpiredRuns(rootCtx); err != nil {
					log.Warn("expired lease sweeper error", "err", err)
				} else if n > 0 {
					log.Info("recovered expired-lease agent runs", "count", n)
				}
			}
		}
	}()

	// 6. 主任务分发器：阻塞消费 Redis Streams 加权优先级队列直至收到停机信号
	dispatch := func(ctx context.Context, env domain.TaskEnvelope) error {
		switch env.Type {
		case domain.TaskTypeRAGIngest:
			var p domain.RAGIngestPayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				return fmt.Errorf("decode rag ingest payload: %w", err)
			}
			return ragSvc.ProcessIngestJob(ctx, p.TenantID, p.DocumentID)

		case domain.TaskTypeAgentRun:
			var p domain.AgentRunPayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				return fmt.Errorf("decode agent run payload: %w", err)
			}
			return agentEngine.ExecuteRun(ctx, p.RunID)

		default:
			return fmt.Errorf("unsupported task type: %s", env.Type)
		}
	}

	log.Info("AetherGate Async Worker started",
		"worker_id", workerID,
		"concurrency", cfg.WorkerConcurrency,
		"health_addr", cfg.WorkerAddr,
		"redis", cfg.RedisAddr,
	)

	if err := rsQueue.RunConsumer(rootCtx, workerID, cfg.WorkerConcurrency, dispatch); err != nil {
		log.Error("worker consumer stopped with error", "err", err)
	}

	// 7. 优雅退出清理资源
	bgWG.Wait()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = healthSrv.Shutdown(shutCtx)
	shutCancel()

	_ = rdb.Close()
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	otelCtx, otelCancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = shutdownOTel(otelCtx)
	otelCancel()

	log.Info("AetherGate Async Worker exited cleanly", "worker_id", workerID)
}
