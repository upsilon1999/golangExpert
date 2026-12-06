package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/event"
	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/idempotency"
	"github.com/golangExpert/lab01-redpanda-zero-to-one/internal/processor"
)

// kafkaDLQPublisher 使用同一个或独立的 franz-go Client 将死信同步投递到 *.dlq Topic。
type kafkaDLQPublisher struct {
	client   *kgo.Client
	dlqTopic string
}

func (p *kafkaDLQPublisher) PublishDLQ(ctx context.Context, msg processor.DLQMessage) error {
	headersMap := msg.Headers()
	headers := make([]kgo.RecordHeader, 0, len(headersMap))
	for k, v := range headersMap {
		headers = append(headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
	}

	rec := &kgo.Record{
		Topic:   p.dlqTopic,
		Key:     msg.Key,
		Value:   msg.Value,
		Headers: headers,
	}

	// 使用独立超时上下文保护死信写入，必须确认 Broker 落盘成功才能提交原消息 Offset。
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return p.client.ProduceSync(pubCtx, rec).FirstErr()
}

func main() {
	var (
		brokersFlag   = flag.String("brokers", "localhost:19092", "Redpanda/Kafka seed brokers (comma separated)")
		topic         = flag.String("topic", "lab01.orders", "Topic to consume")
		dlqTopic      = flag.String("dlq-topic", "lab01.orders.dlq", "DLQ topic for poison/failed records")
		group         = flag.String("group", "lab01-order-consumers", "Consumer group ID")
		name          = flag.String("name", "worker-1", "Human-readable worker name for logs")
		delay         = flag.Duration("delay", 250*time.Millisecond, "Simulated DB/business processing duration per record")
		enableIdemp   = flag.Bool("idempotent", true, "Enable cross-process idempotency deduplication")
		dedupDir      = flag.String("dedup-dir", ".dedup-state", "Shared directory for cross-process FileStore deduplication")
		mode          = flag.String("mode", "at-least-once", "Mode: at-least-once | crash-before-commit")
		crashAfter    = flag.Int("crash-after", 1, "When mode=crash-before-commit, crash immediately after processing N records BEFORE committing offset")
		failTransient = flag.Bool("fail-transient", false, "Simulate transient downstream failure on every order to observe retry + DLQ")
		maxRetries     = flag.Int("max-retries", 2, "Max retries for transient errors before routing to DLQ")
		maxMessages    = flag.Int("max-messages", 0, "Stop cleanly after handling N records (0 = run forever until Ctrl+C)")
		sessionTimeout = flag.Duration("session-timeout", 10*time.Second, "Consumer group session timeout (production default is 45s; 10s makes crash rebalance faster to observe)")
	)
	flag.Parse()

	brokers := splitBrokers(*brokersFlag)

	var store idempotency.Store
	if *enableIdemp {
		fs, err := idempotency.NewFileStore(*dedupDir)
		if err != nil {
			fatalf("init idempotency file store failed: %v", err)
		}
		store = fs
	}

	// 1. 监听 Ctrl+C (SIGINT) 与 SIGTERM，确保优雅提交并主动 LeaveGroup
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 2. 初始化生产级 franz-go 消费者（关闭自动提交 + 启用 Poll 期 Rebalance 保护）
	heartbeatInterval := *sessionTimeout / 3
	if heartbeatInterval < time.Second {
		heartbeatInterval = time.Second
	}
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(*group),
		kgo.ConsumeTopics(*topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.SessionTimeout(*sessionTimeout),
		kgo.HeartbeatInterval(heartbeatInterval),
		kgo.RequiredAcks(kgo.AllISRAcks()), // 同时用于向 DLQ 同步可靠投递
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, assigned map[string][]int32) {
			fmt.Printf("\n[%s] >>> REBALANCE ASSIGNED partitions: %v\n", *name, assigned)
		}),
		kgo.OnPartitionsRevoked(func(c context.Context, cl *kgo.Client, revoked map[string][]int32) {
			fmt.Printf("\n[%s] <<< REBALANCE REVOKED partitions: %v (flushing uncommitted offsets)\n", *name, revoked)
			if err := cl.CommitUncommittedOffsets(c); err != nil {
				fmt.Fprintf(os.Stderr, "[%s] commit on revoke failed: %v\n", *name, err)
			}
		}),
	)
	if err != nil {
		fatalf("create franz-go consumer failed: %v", err)
	}
	// Close 会主动向 Group Coordinator 发送 LeaveGroup，使同伴在毫秒级接管分区！
	defer func() {
		fmt.Printf("[%s] Closing client and leaving consumer group %q...\n", *name, *group)
		client.Close()
	}()

	// 3. 构造核心业务处理器
	dlqPub := &kafkaDLQPublisher{client: client, dlqTopic: *dlqTopic}
	proc, err := processor.New(processor.Config{
		EnableIdempotency: *enableIdemp,
		MaxRetries:        *maxRetries,
		BaseBackoff:       200 * time.Millisecond,
	}, store, dlqPub, func(bizCtx context.Context, evt event.OrderEvent) error {
		if *delay > 0 {
			timer := time.NewTimer(*delay)
			select {
			case <-bizCtx.Done():
				timer.Stop()
				return bizCtx.Err()
			case <-timer.C:
			}
		}
		if *failTransient {
			return errors.New("simulated downstream DB timeout (transient)")
		}
		// 此处即真实的业务落库副作用（如扣减库存/记账）
		return nil
	})
	if err != nil {
		fatalf("init processor failed: %v", err)
	}

	fmt.Printf("=== Consumer [%s] Started ===\n", *name)
	fmt.Printf("Brokers: %s | Group: %s | Topic: %s | DLQ: %s\n", strings.Join(brokers, ","), *group, *topic, *dlqTopic)
	fmt.Printf("Mode: %s | Idempotent: %v (dir=%s) | Delay: %s | Press Ctrl+C to stop\n\n",
		*mode, *enableIdemp, *dedupDir, *delay)

	var handledTotal, processedBiz, skippedDup, sentDLQ int

	for {
		fetches := client.PollFetches(ctx)
		if fetches.IsClientClosed() || errors.Is(fetches.Err(), context.Canceled) {
			break
		}

		// 将每轮处理包裹在函数内，并用 defer client.AllowRebalance() 保证无论提前 return 还是正常结束，
		// 都 100% 释放 Rebalance 锁，彻底杜绝消费者组卡死！
		shouldExit := func() bool {
			defer client.AllowRebalance()

			fetches.EachError(func(t string, p int32, err error) {
				fmt.Fprintf(os.Stderr, "[%s] fetch error topic=%s partition=%d: %v\n", *name, t, p, err)
			})

			var stopNow bool
			fetches.EachPartition(func(p kgo.FetchTopicPartition) {
				if stopNow {
					return
				}
				for _, rec := range p.Records {
					if ctx.Err() != nil {
						stopNow = true
						return
					}

					res, procErr := proc.Process(ctx, processor.IncomingRecord{
						Topic:     rec.Topic,
						Partition: rec.Partition,
						Offset:    rec.Offset,
						Key:       rec.Key,
						Value:     rec.Value,
					})
					if procErr != nil {
						if errors.Is(procErr, context.Canceled) {
							stopNow = true
							return
						}
						fmt.Fprintf(os.Stderr, "[%s] FATAL processing P=%d Off=%d (NOT committing offset!): %v\n",
							*name, rec.Partition, rec.Offset, procErr)
						return
					}

					handledTotal++
					switch res.Outcome {
					case processor.OutcomeProcessed:
						processedBiz++
						fmt.Printf("[%s] [PROCESSED] P=%d Off=%-4d Order=%-16s Status=%-9s EventID=%s (biz_exec_total=%d)\n",
							*name, rec.Partition, rec.Offset, res.Event.OrderID, res.Event.Status, res.Event.EventID, processedBiz)
					case processor.OutcomeDuplicate:
						skippedDup++
						fmt.Printf("[%s] [SKIP_DUP ] P=%d Off=%-4d Order=%-16s EventID=%s -> blocked by idempotency store!\n",
							*name, rec.Partition, rec.Offset, res.Event.OrderID, res.Event.EventID)
					case processor.OutcomeSentToDLQ:
						sentDLQ++
						fmt.Printf("[%s] [-> DLQ   ] P=%d Off=%-4d Key=%-16s Attempts=%d Reason=%s\n",
							*name, rec.Partition, rec.Offset, string(rec.Key), res.Attempts, res.Reason)
					}

					// 教学故障注入模式：故意在业务已执行成功、但 Commit Offset 之前立刻硬崩溃！
					// 用于 100% 复现 At-least-once 重投现象，检验后续接管消费者的幂等去重护盾。
					if *mode == "crash-before-commit" && handledTotal >= *crashAfter {
						fmt.Printf("\n[%s] 💥 SIMULATED CRASH! Business succeeded for P=%d Off=%d, but process died BEFORE committing offset!\n",
							*name, rec.Partition, rec.Offset)
						fmt.Printf("[%s] Notice: we did NOT call client.Close() or CommitRecords() — simulating sudden kill -9 / power loss!\n", *name)
						fmt.Printf("[%s] Next consumer will wait up to %s (SessionTimeout) for broker to detect heartbeat loss and rebalance.\n", *name, *sessionTimeout)
						os.Exit(1)
					}

					// 使用独立短超时 Context 执行 Commit，避免在按 Ctrl+C 最后一毫秒丢弃已完成的提交！
					commitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					commitErr := client.CommitRecords(commitCtx, rec)
					cancel()
					if commitErr != nil {
						fmt.Fprintf(os.Stderr, "[%s] commit failed P=%d Off=%d: %v\n", *name, rec.Partition, rec.Offset, commitErr)
						return
					}

					if *maxMessages > 0 && handledTotal >= *maxMessages {
						stopNow = true
						return
					}
				}
			})
			return stopNow
		}()

		if shouldExit {
			break
		}
	}

	fmt.Printf("\n=== Consumer [%s] Summary: handled=%d | processed=%d | dup_skipped=%d | sent_to_dlq=%d ===\n",
		*name, handledTotal, processedBiz, skippedDup, sentDLQ)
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

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}
