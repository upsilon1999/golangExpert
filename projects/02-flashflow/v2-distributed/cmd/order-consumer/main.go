package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"example.com/flashflow-v2/gen/inventoryv1"
	"example.com/flashflow-v2/internal/cache"
	"example.com/flashflow-v2/internal/config"
	"example.com/flashflow-v2/internal/consumer"
	"example.com/flashflow-v2/internal/db"
	"example.com/flashflow-v2/internal/inventoryrpc"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/repository/pg"
	"example.com/flashflow-v2/internal/resilience"
	"example.com/flashflow-v2/internal/telemetry"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load("flashflow-order-consumer")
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

	pool, err := db.NewPool(rootCtx, cfg.DatabaseURL, 8, 1, cfg.DBMaxConnIdle)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(rootCtx, pool); err != nil {
		logger.Error("apply v2 migrations failed", "err", err)
		os.Exit(1)
	}

	redisClient := redis.NewClient(&redis.Options{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
	defer func() { _ = redisClient.Close() }()

	if err := mq.EnsureTopics(rootCtx, cfg.KafkaBrokers, cfg.TopicPartitions, cfg.OrderCreatedTopic, cfg.OrderDLQTopic); err != nil {
		logger.Error("ensure redpanda topics failed", "err", err)
		os.Exit(1)
	}

	dlqPub, err := mq.NewRedpandaPublisher(cfg.KafkaBrokers)
	if err != nil {
		logger.Error("create dlq publisher failed", "err", err)
		os.Exit(1)
	}
	defer dlqPub.Close()

	// 连接独立库存 gRPC 服务（挂载 ClientTracingInterceptor 自动向下游透传 W3C traceparent）
	grpcConn, err := grpc.NewClient(
		cfg.InventoryRPCAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(inventoryrpc.ClientTracingInterceptor()),
	)
	if err != nil {
		logger.Error("create inventory grpc client failed", "addr", cfg.InventoryRPCAddr, "err", err)
		os.Exit(1)
	}
	defer func() { _ = grpcConn.Close() }()

	consumerClient, err := mq.NewRedpandaConsumer(cfg.KafkaBrokers, cfg.ConsumerGroup, cfg.OrderCreatedTopic, logger)
	if err != nil {
		logger.Error("create redpanda consumer failed", "err", err)
		os.Exit(1)
	}
	defer consumerClient.Close()

	proc := consumer.NewProcessor(consumer.ProcessorDeps{
		Store:         pg.NewStore(pool, cfg.DBQueryTimeout),
		InvClient:     inventoryv1.NewInventoryServiceClient(grpcConn),
		StockRollback: cache.NewRedisSeckillStock(redisClient, 24*time.Hour),
		DLQPublisher:  dlqPub,
		DLQTopic:      cfg.OrderDLQTopic,
		ConsumerGroup: cfg.ConsumerGroup,
		Breaker:       resilience.NewCircuitBreaker(5, 5*time.Second),
		MaxRetries:    cfg.ConsumerMaxRetries,
		RPCTimeout:    cfg.ConsumerRPCTimeout,
		Logger:        logger,
	})

	logger.Info("flashflow-v2 order-consumer started",
		"topic", cfg.OrderCreatedTopic,
		"group", cfg.ConsumerGroup,
		"inventory_rpc", cfg.InventoryRPCAddr,
	)

	for {
		fetches := consumerClient.PollFetches(rootCtx)
		if rootCtx.Err() != nil {
			break
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			for _, fe := range errs {
				logger.Warn("kafka fetch error", "topic", fe.Topic, "partition", fe.Partition, "err", fe.Err)
			}
			continue
		}

		fetches.EachRecord(func(rec *kgo.Record) {
			if rootCtx.Err() != nil {
				return
			}
			if err := proc.HandleRecord(rootCtx, rec); err != nil {
				logger.Error("record handling failed (offset NOT committed, will retry)",
					"topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "err", err)
				return
			}
			// 严格手动提交 Offset：只有业务落盘成功或安全转入 DLQ 后才推进位移，杜绝丢单！
			commitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if err := consumerClient.CommitRecords(commitCtx, rec); err != nil {
				logger.Warn("commit kafka offset failed", "partition", rec.Partition, "offset", rec.Offset, "err", err)
			}
			cancel()
		})
	}

	logger.Info("flashflow-v2 order-consumer stopped gracefully")
}
