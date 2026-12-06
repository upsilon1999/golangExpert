package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/event"
)

func main() {
	var (
		brokersFlag = flag.String("brokers", "localhost:19092", "Redpanda/Kafka seed brokers (comma separated)")
		topic       = flag.String("topic", "lab01.orders", "Target topic name")
		dlqTopic    = flag.String("dlq-topic", "lab01.orders.dlq", "DLQ topic name (auto-created)")
		partitions  = flag.Int("partitions", 3, "Partition count when auto-creating topics")
		scenario    = flag.String("scenario", "basic", "Scenario: basic | ordering | duplicate | poison | burst")
		count       = flag.Int("count", 60, "Message count for burst scenario")
		noKey       = flag.Bool("no-key", false, "Omit message Key (demonstrate out-of-order partitioning in ordering scenario)")
		resetTopic  = flag.Bool("reset-topic", false, "Delete and recreate topics before producing")
	)
	flag.Parse()

	brokers := splitBrokers(*brokersFlag)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	opts := []kgo.Opt{
		kgo.SeedBrokers(brokers...),
		// 生产防丢底线：要求主副本及所有 ISR 副本落盘确认（franz-go 会自动开启幂等写）
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerBatchCompression(kgo.SnappyCompression()),
		kgo.RecordDeliveryTimeout(10 * time.Second),
	}
	if *noKey {
		// 默认 StickyKeyPartitioner 会把小批次无 Key 消息粘在同一分区；
		// 教学对照模式下切为 RoundRobinPartitioner，模拟生产多实例无 Key 发消息被打散到多个分区的真实乱序现场！
		opts = append(opts, kgo.RecordPartitioner(kgo.RoundRobinPartitioner()))
	}

	client, err := kgo.NewClient(opts...)
	if err != nil {
		fatalf("create franz-go producer failed: %v", err)
	}
	defer client.Close()

	// 确保主 Topic 和 DLQ Topic 都已按指定分区数建好，避免隐式自动建出 1 分区 Topic。
	if err := ensureTopics(ctx, client, []string{*topic, *dlqTopic}, int32(*partitions), *resetTopic); err != nil {
		fatalf("ensure topics failed: %v", err)
	}

	records, err := buildScenarioRecords(*scenario, *topic, *count, *noKey)
	if err != nil {
		fatalf("build scenario failed: %v", err)
	}

	fmt.Printf("=== Producer Scenario: %s | Topic: %s | Records: %d | Brokers: %s ===\n",
		*scenario, *topic, len(records), strings.Join(brokers, ","))

	for i, rec := range records {
		// 使用 ProduceSync 确保每一条实验消息的 Partition 与 Offset 都实时确定并清晰打印
		if err := client.ProduceSync(ctx, rec).FirstErr(); err != nil {
			fatalf("produce record #%d failed: %v", i+1, err)
		}
		keyStr := "<nil>"
		if len(rec.Key) > 0 {
			keyStr = string(rec.Key)
		}
		fmt.Printf("[%02d/%02d] Sent -> Partition=%d Offset=%-4d Key=%-14s Value=%s\n",
			i+1, len(records), rec.Partition, rec.Offset, keyStr, truncate(string(rec.Value), 110))
	}

	fmt.Printf("\nDone! Open Redpanda Console to inspect: http://localhost:8085/topics/%s\n", *topic)
}

func ensureTopics(ctx context.Context, client *kgo.Client, topics []string, partitions int32, reset bool) error {
	adm := kadm.NewClient(client)

	if reset {
		fmt.Printf("[Admin] Resetting topics %v...\n", topics)
		delResp, err := adm.DeleteTopics(ctx, topics...)
		if err != nil {
			return fmt.Errorf("delete topics: %w", err)
		}
		for _, r := range delResp {
			if r.Err != nil && !errors.Is(r.Err, kerr.UnknownTopicOrPartition) {
				return fmt.Errorf("delete topic %s: %w", r.Topic, r.Err)
			}
		}
		// 给单节点 Redpanda 短暂元数据传播窗口
		time.Sleep(500 * time.Millisecond)
	}

	resp, err := adm.CreateTopics(ctx, partitions, 1, nil, topics...)
	if err != nil {
		return fmt.Errorf("create topics: %w", err)
	}
	for _, r := range resp {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create topic %s: %w", r.Topic, r.Err)
		}
		if r.Err == nil {
			fmt.Printf("[Admin] Created topic %q with %d partitions (replication=1)\n", r.Topic, partitions)
		}
	}
	return nil
}

func buildScenarioRecords(scenario, topic string, burstCount int, noKey bool) ([]*kgo.Record, error) {
	now := time.Now().UTC()
	runTag := now.Format("150405")

	makeRecord := func(key string, evt event.OrderEvent) (*kgo.Record, error) {
		raw, err := json.Marshal(evt)
		if err != nil {
			return nil, err
		}
		rec := &kgo.Record{
			Topic: topic,
			Value: raw,
			Headers: []kgo.RecordHeader{
				{Key: "content-type", Value: []byte("application/json")},
				{Key: "event-type", Value: []byte(evt.Status)},
			},
		}
		if !noKey && key != "" {
			rec.Key = []byte(key)
		}
		return rec, nil
	}

	switch scenario {
	case "basic":
		var out []*kgo.Record
		for i := 1; i <= 12; i++ {
			orderID := fmt.Sprintf("ORD-%s-%02d", runTag, i)
			rec, err := makeRecord(orderID, event.OrderEvent{
				EventID:     fmt.Sprintf("evt-%s-%02d", runTag, i),
				OrderID:     orderID,
				UserID:      fmt.Sprintf("user-%02d", (i%4)+1),
				Status:      "CREATED",
				AmountCents: int64(1990 * i),
				OccurredAt:  now,
			})
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
		return out, nil

	case "ordering":
		// 同一笔订单的 5 个严格状态跃迁：
		// - 默认携带 Key=ORD-SEQ-001：100% 落入同一个 Partition，Offset 严格连续
		// - 传入 -no-key 时：可能被打散到不同 Partition，多消费者并发消费时就会乱序！
		orderID := fmt.Sprintf("ORD-SEQ-%s", runTag)
		steps := []string{"CREATED", "PAID", "PACKED", "SHIPPED", "DELIVERED"}
		var out []*kgo.Record
		for i, st := range steps {
			rec, err := makeRecord(orderID, event.OrderEvent{
				EventID:     fmt.Sprintf("evt-seq-%s-%d-%s", runTag, i+1, strings.ToLower(st)),
				OrderID:     orderID,
				UserID:      "user-vip-1",
				Status:      st,
				AmountCents: 29900,
				OccurredAt:  now.Add(time.Duration(i) * time.Second),
			})
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
		return out, nil

	case "duplicate":
		// 故意发送 3 条具有完全相同 EventID 的消息，模拟网络超时重发或 Outbox 重投。
		// 观察消费者：开启 -idempotent=true 时只执行 1 次业务、后 2 次精准拦截跳过！
		sharedEventID := fmt.Sprintf("evt-dup-%s", runTag)
		orderID := fmt.Sprintf("ORD-DUP-%s", runTag)
		var out []*kgo.Record
		for i := 1; i <= 3; i++ {
			rec, err := makeRecord(orderID, event.OrderEvent{
				EventID:     sharedEventID,
				OrderID:     orderID,
				UserID:      "user-88",
				Status:      "PAID",
				AmountCents: 19900,
				OccurredAt:  now,
			})
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
		return out, nil

	case "poison":
		// 在正常订单中间夹杂 2 条毒丸消息（损坏 JSON + 负数金额），
		// 验证消费端自动将毒丸送入 lab01.orders.dlq，后面的正常订单零阻塞继续成功履约！
		goodBefore, err := makeRecord("ORD-GOOD-1", event.OrderEvent{
			EventID:     fmt.Sprintf("evt-good-before-%s", runTag),
			OrderID:     "ORD-GOOD-1",
			UserID:      "user-10",
			Status:      "CREATED",
			AmountCents: 4900,
			OccurredAt:  now,
		})
		if err != nil {
			return nil, err
		}

		brokenJSON := &kgo.Record{
			Topic: topic,
			Key:   []byte("ORD-POISON-JSON"),
			Value: []byte(`{"event_id":"evt-broken-json", "order_id": "ORD-POISON-JSON", broken...`),
		}

		negativeAmount, err := makeRecord("ORD-POISON-AMT", event.OrderEvent{
			EventID:     fmt.Sprintf("evt-negative-%s", runTag),
			OrderID:     "ORD-POISON-AMT",
			UserID:      "user-11",
			Status:      "CREATED",
			AmountCents: -999,
			OccurredAt:  now,
		})
		if err != nil {
			return nil, err
		}

		goodAfter, err := makeRecord("ORD-GOOD-2", event.OrderEvent{
			EventID:     fmt.Sprintf("evt-good-after-%s", runTag),
			OrderID:     "ORD-GOOD-2",
			UserID:      "user-12",
			Status:      "CREATED",
			AmountCents: 8800,
			OccurredAt:  now,
		})
		if err != nil {
			return nil, err
		}

		return []*kgo.Record{goodBefore, brokenJSON, negativeAmount, goodAfter}, nil

	case "burst":
		if burstCount <= 0 {
			burstCount = 60
		}
		var out []*kgo.Record
		for i := 1; i <= burstCount; i++ {
			orderID := fmt.Sprintf("ORD-BURST-%s-%03d", runTag, i)
			rec, err := makeRecord(orderID, event.OrderEvent{
				EventID:     fmt.Sprintf("evt-burst-%s-%03d", runTag, i),
				OrderID:     orderID,
				UserID:      fmt.Sprintf("user-%02d", (i%10)+1),
				Status:      "CREATED",
				AmountCents: int64(1000 + (i%5)*500),
				OccurredAt:  now,
			})
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
		return out, nil

	default:
		return nil, fmt.Errorf("unknown scenario %q (supported: basic | ordering | duplicate | poison | burst)", scenario)
	}
}

func splitBrokers(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}
