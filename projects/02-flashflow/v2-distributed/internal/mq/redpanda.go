package mq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"example.com/flashflow-v2/internal/telemetry"
)

const (
	HeaderTraceParent = "traceparent"
	HeaderEventID     = "x-event-id"
)

// EnsureTopics 幂等确保所需 Redpanda Topic 存在（带指定分区数），避免学员首次启动因 Topic 不存在而报错。
func EnsureTopics(ctx context.Context, brokers []string, partitions int32, topics ...string) error {
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return fmt.Errorf("create admin kafka client: %w", err)
	}
	defer cl.Close()

	adm := kadm.NewClient(cl)
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if partitions <= 0 {
		partitions = 3
	}
	resps, err := adm.CreateTopics(reqCtx, partitions, 1, nil, topics...)
	if err != nil {
		return fmt.Errorf("create topics %v: %w", topics, err)
	}
	for _, r := range resps {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create topic %s: %w", r.Topic, r.Err)
		}
	}
	return nil
}

// Publisher 抽象消息发布能力，方便 Outbox Relay 和 Consumer DLQ 单元测试零 Redpanda 运行。
type Publisher interface {
	Publish(ctx context.Context, topic, key string, value []byte, headers map[string]string) error
	Close()
}

// RedpandaPublisher 基于 twmb/franz-go 的生产级幂等 Producer（RequiredAcks=AllIsr，防消息丢失）。
type RedpandaPublisher struct {
	client *kgo.Client
}

func NewRedpandaPublisher(brokers []string) (*RedpandaPublisher, error) {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerBatchCompression(kgo.SnappyCompression()),
		kgo.AllowAutoTopicCreation(),
	)
	if err != nil {
		return nil, fmt.Errorf("create redpanda publisher: %w", err)
	}
	return &RedpandaPublisher{client: cl}, nil
}

func (p *RedpandaPublisher) Publish(ctx context.Context, topic, key string, value []byte, headers map[string]string) error {
	rec := &kgo.Record{
		Topic: topic,
		Key:   []byte(key),
		Value: value,
	}
	for k, v := range headers {
		if v != "" {
			rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
		}
	}
	return p.client.ProduceSync(ctx, rec).FirstErr()
}

func (p *RedpandaPublisher) Close() {
	if p != nil && p.client != nil {
		p.client.Close()
	}
}

// PublishDLQ 将死信消息序列化并投递到指定 DLQ Topic。
func PublishDLQ(ctx context.Context, pub Publisher, dlqTopic string, env DLQEnvelope) error {
	if pub == nil {
		return nil
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal dlq envelope: %w", err)
	}
	headers := map[string]string{
		HeaderEventID:     env.EventID,
		HeaderTraceParent: telemetry.InjectTraceParent(ctx),
	}
	return pub.Publish(ctx, dlqTopic, env.OrderNo, raw, headers)
}

// RecordHeaderValue 从 Kafka Record Headers 中提取指定 Key 的值。
func RecordHeaderValue(rec *kgo.Record, key string) string {
	for _, h := range rec.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// NewRedpandaConsumer 创建手动提交 Offset 的 Consumer Group 客户端（严禁 AutoCommit 防未落库丢消息）。
func NewRedpandaConsumer(brokers []string, group, topic string, logger *slog.Logger) (*kgo.Client, error) {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return nil, fmt.Errorf("create redpanda consumer: %w", err)
	}
	if logger != nil {
		logger.Info("redpanda consumer client created", "brokers", brokers, "group", group, "topic", topic)
	}
	return cl, nil
}
