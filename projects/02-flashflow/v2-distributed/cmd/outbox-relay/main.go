package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/flashflow-v2/internal/config"
	"example.com/flashflow-v2/internal/db"
	"example.com/flashflow-v2/internal/db/sqlc"
	"example.com/flashflow-v2/internal/mq"
	"example.com/flashflow-v2/internal/outbox"
	"example.com/flashflow-v2/internal/telemetry"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load("flashflow-outbox-relay")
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

	pool, err := db.NewPool(rootCtx, cfg.DatabaseURL, 6, 1, cfg.DBMaxConnIdle)
	if err != nil {
		logger.Error("connect postgres failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.ApplyEmbeddedMigrations(rootCtx, pool); err != nil {
		logger.Error("apply v2 migrations failed", "err", err)
		os.Exit(1)
	}

	if err := mq.EnsureTopics(rootCtx, cfg.KafkaBrokers, cfg.TopicPartitions, cfg.OrderCreatedTopic, cfg.OrderDLQTopic); err != nil {
		logger.Error("ensure redpanda topics failed", "brokers", cfg.KafkaBrokers, "err", err)
		os.Exit(1)
	}

	pub, err := mq.NewRedpandaPublisher(cfg.KafkaBrokers)
	if err != nil {
		logger.Error("create redpanda publisher failed", "err", err)
		os.Exit(1)
	}
	defer pub.Close()

	relay := outbox.NewRelay(
		sqlc.New(pool),
		pub,
		cfg.OutboxBatchSize,
		cfg.OutboxMaxRetries,
		cfg.OutboxPollInterval,
		logger,
	)

	relay.Run(rootCtx)
}
