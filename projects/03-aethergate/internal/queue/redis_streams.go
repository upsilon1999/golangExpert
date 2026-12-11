package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RedisStreamQueue 基于 Redis 5.0+ 原生 Streams 实现的轻量级生产作业队列：
//   - 3 级加权优先级流（critical:3, default:2, low:1），高优插队且绝不饿死低优任务；
//   - SET NX EX 幂等防重（UniqueKey），防止前端连点重复触发高昂 Embedding/Agent 任务；
//   - XREADGROUP + PEL（待确认列表）+ XAUTOCLAIM 后台孤儿捞回：Worker 崩溃/OOMKill 绝不丢任务；
//   - 失败指数退避重试 + 超过 MaxRetries 自动投递至死信流（DLQ）供人工审计重放。
type RedisStreamQueue struct {
	rdb          *redis.Client
	prefix       string
	group        string
	claimMinIdle time.Duration
	metrics      *telemetry.Metrics
	log          *slog.Logger
}

var _ domain.TaskQueue = (*RedisStreamQueue)(nil)

// NewRedisStreamQueue 创建基于 Redis Streams 的异步作业队列。
func NewRedisStreamQueue(rdb *redis.Client, prefix string, metrics *telemetry.Metrics, log *slog.Logger) *RedisStreamQueue {
	if strings.TrimSpace(prefix) == "" {
		prefix = "aethergate:q"
	}
	if log == nil {
		log = slog.Default()
	}
	return &RedisStreamQueue{
		rdb:          rdb,
		prefix:       prefix,
		group:        "aethergate-workers",
		claimMinIdle: 30 * time.Second,
		metrics:      metrics,
		log:          log,
	}
}

func (q *RedisStreamQueue) streamKey(prio domain.TaskPriority) string {
	switch prio {
	case domain.PriorityCritical:
		return q.prefix + ":stream:critical"
	case domain.PriorityLow:
		return q.prefix + ":stream:low"
	default:
		return q.prefix + ":stream:default"
	}
}

func (q *RedisStreamQueue) dlqKey() string {
	return q.prefix + ":dlq"
}

func (q *RedisStreamQueue) allPriorities() []domain.TaskPriority {
	return []domain.TaskPriority{
		domain.PriorityCritical,
		domain.PriorityDefault,
		domain.PriorityLow,
	}
}

// EnsureGroups 幂等初始化全部优先级流的 Consumer Group（使用 MKSTREAM 自动创建空流）。
func (q *RedisStreamQueue) EnsureGroups(ctx context.Context) error {
	for _, prio := range q.allPriorities() {
		err := q.rdb.XGroupCreateMkStream(ctx, q.streamKey(prio), q.group, "0").Err()
		if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
			return fmt.Errorf("create consumer group on %s: %w", q.streamKey(prio), err)
		}
	}
	return nil
}

// Enqueue 将任务投递到对应优先级 Stream；若配置了 UniqueKey 且窗口内已存在，则幂等跳过返回 false。
func (q *RedisStreamQueue) Enqueue(ctx context.Context, env domain.TaskEnvelope, uniqueTTL time.Duration) (bool, error) {
	if env.ID == "" {
		env.ID = "task-" + uuid.NewString()[:12]
	}
	if env.Priority == "" {
		env.Priority = domain.PriorityDefault
	}
	if env.MaxRetries <= 0 {
		env.MaxRetries = 3
	}
	if env.EnqueuedAt.IsZero() {
		env.EnqueuedAt = time.Now().UTC()
	}

	if env.UniqueKey != "" && uniqueTTL > 0 {
		uniqRedisKey := q.prefix + ":uniq:" + env.UniqueKey
		acquired, err := q.rdb.SetNX(ctx, uniqRedisKey, env.ID, uniqueTTL).Result()
		if err != nil {
			return false, fmt.Errorf("redis unique dedupe: %w", err)
		}
		if !acquired {
			return false, nil
		}
	}

	raw, err := json.Marshal(env)
	if err != nil {
		return false, err
	}
	if err := q.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: q.streamKey(env.Priority),
		MaxLen: 100_000,
		Approx: true,
		Values: map[string]any{
			"envelope": string(raw),
		},
	}).Err(); err != nil {
		return false, fmt.Errorf("redis xadd: %w", err)
	}
	return true, nil
}

// Stats 返回各优先级 Stream 长度、PEL 未确认数及 DLQ 死信深度快照。
func (q *RedisStreamQueue) Stats(ctx context.Context) (domain.QueueStats, error) {
	stats := domain.QueueStats{
		Backend:       "redis-streams",
		PendingByPrio: make(map[string]int64, 3),
		PELByPrio:     make(map[string]int64, 3),
	}
	for _, prio := range q.allPriorities() {
		key := q.streamKey(prio)
		length, err := q.rdb.XLen(ctx, key).Result()
		if err == nil {
			stats.PendingByPrio[string(prio)] = length
		}
		pending, err := q.rdb.XPending(ctx, key, q.group).Result()
		if err == nil && pending != nil {
			stats.PELByPrio[string(prio)] = pending.Count
		}
	}
	if dlqLen, err := q.rdb.XLen(ctx, q.dlqKey()).Result(); err == nil {
		stats.DLQDepth = dlqLen
	}
	return stats, nil
}

// RunConsumer 启动多协程加权优先级消费者与 PEL 崩溃恢复巡检，直至 ctx 取消并等待在途任务优雅收尾。
func (q *RedisStreamQueue) RunConsumer(ctx context.Context, workerID string, concurrency int, handler domain.TaskHandler) error {
	if concurrency <= 0 {
		concurrency = 4
	}
	if strings.TrimSpace(workerID) == "" {
		workerID = "worker-" + uuid.NewString()[:8]
	}
	if err := q.EnsureGroups(ctx); err != nil {
		return err
	}

	// 加权轮询序列（critical:3, default:2, low:1），高优快速响应且绝不饿死低优流
	weightedOrder := []domain.TaskPriority{
		domain.PriorityCritical,
		domain.PriorityCritical,
		domain.PriorityDefault,
		domain.PriorityCritical,
		domain.PriorityDefault,
		domain.PriorityLow,
	}

	var wg sync.WaitGroup

	// 1. 启动崩溃孤儿任务捞回协程（定期对各流执行 XAUTOCLAIM）
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, prio := range q.allPriorities() {
					q.reclaimStaleMessages(ctx, prio, workerID+"-reclaimer", handler)
				}
			}
		}
	}()

	// 2. 启动 N 个并发 Worker 协程
	for i := 0; i < concurrency; i++ {
		consumerName := fmt.Sprintf("%s-c%d", workerID, i+1)
		wg.Add(1)
		go func(slot int, name string) {
			defer wg.Done()
			cursor := slot % len(weightedOrder)
			for {
				if ctx.Err() != nil {
					return
				}

				pulled := false
				// 先按加权顺序做一轮快速非阻塞扫描，优先处理高优流
				for step := 0; step < len(weightedOrder); step++ {
					prio := weightedOrder[(cursor+step)%len(weightedOrder)]
					msgs, err := q.readOne(ctx, prio, name, 0)
					if err != nil {
						if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
							q.log.Warn("redis xreadgroup poll error", "stream", q.streamKey(prio), "err", err)
						}
						continue
					}
					if len(msgs) > 0 {
						cursor = (cursor + step + 1) % len(weightedOrder)
						pulled = true
						for _, m := range msgs {
							q.processMessage(ctx, prio, m, handler)
						}
						break
					}
				}

				if !pulled {
					// 全部流暂时空闲：同时阻塞等待三条流最多 1 秒，兼顾低延迟与快速响应停机信号
					q.readAnyBlocking(ctx, name, time.Second, handler)
				}
			}
		}(i, consumerName)
	}

	<-ctx.Done()
	wg.Wait()
	return nil
}

func (q *RedisStreamQueue) readOne(ctx context.Context, prio domain.TaskPriority, consumer string, block time.Duration) ([]redis.XMessage, error) {
	res, err := q.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    q.group,
		Consumer: consumer,
		Streams:  []string{q.streamKey(prio), ">"},
		Count:    1,
		Block:    block,
	}).Result()
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return nil, nil
	}
	return res[0].Messages, nil
}

func (q *RedisStreamQueue) readAnyBlocking(ctx context.Context, consumer string, block time.Duration, handler domain.TaskHandler) {
	streams := []string{
		q.streamKey(domain.PriorityCritical),
		q.streamKey(domain.PriorityDefault),
		q.streamKey(domain.PriorityLow),
		">", ">", ">",
	}
	res, err := q.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group:    q.group,
		Consumer: consumer,
		Streams:  streams,
		Count:    1,
		Block:    block,
	}).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
			q.log.Warn("redis blocking xreadgroup error", "err", err)
			time.Sleep(200 * time.Millisecond)
		}
		return
	}
	for _, st := range res {
		prio := q.priorityFromKey(st.Stream)
		for _, m := range st.Messages {
			q.processMessage(ctx, prio, m, handler)
		}
	}
}

func (q *RedisStreamQueue) reclaimStaleMessages(ctx context.Context, prio domain.TaskPriority, consumer string, handler domain.TaskHandler) {
	msgs, _, err := q.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream:   q.streamKey(prio),
		Group:    q.group,
		Consumer: consumer,
		MinIdle:  q.claimMinIdle,
		Start:    "0-0",
		Count:    10,
	}).Result()
	if err != nil || len(msgs) == 0 {
		return
	}
	q.log.Warn("reclaimed stale PEL tasks via XAUTOCLAIM", "priority", prio, "count", len(msgs))
	for _, m := range msgs {
		q.processMessage(ctx, prio, m, handler)
	}
}

func (q *RedisStreamQueue) processMessage(ctx context.Context, prio domain.TaskPriority, msg redis.XMessage, handler domain.TaskHandler) {
	streamKey := q.streamKey(prio)
	rawStr, _ := msg.Values["envelope"].(string)
	var env domain.TaskEnvelope
	if err := json.Unmarshal([]byte(rawStr), &env); err != nil {
		q.log.Error("corrupt task envelope, routing to DLQ", "stream_id", msg.ID, "err", err)
		q.sendToDLQ(context.WithoutCancel(ctx), env, rawStr, "corrupt json: "+err.Error())
		_ = q.rdb.XAck(context.WithoutCancel(ctx), streamKey, q.group, msg.ID).Err()
		return
	}
	env.StreamID = msg.ID

	err := handler(ctx, env)
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()

	if err == nil {
		_ = q.rdb.XAck(ackCtx, streamKey, q.group, msg.ID).Err()
		if env.UniqueKey != "" {
			_ = q.rdb.Del(ackCtx, q.prefix+":uniq:"+env.UniqueKey).Err()
		}
		if q.metrics != nil {
			q.metrics.WorkerTasksProcessed.WithLabelValues(string(env.Type), "ok").Inc()
		}
		return
	}

	// 如果是进程正在优雅停机引发的取消，故意不 XACK，保留在 PEL 中等重启/其他节点捞回！
	if ctx.Err() != nil {
		q.log.Warn("worker shutting down mid-task, leaving message in PEL for recovery", "task_id", env.ID, "stream_id", msg.ID)
		return
	}

	env.Attempt++
	if env.Attempt < env.MaxRetries {
		// 指数退避后重入队并 ACK 原消息（释放 PEL）
		backoff := time.Duration(1<<uint(env.Attempt-1)) * time.Second
		if backoff > 10*time.Second {
			backoff = 10 * time.Second
		}
		q.log.Warn("task failed, retrying with backoff",
			"task_id", env.ID,
			"type", env.Type,
			"attempt", env.Attempt,
			"max_retries", env.MaxRetries,
			"backoff", backoff,
			"err", err,
		)
		if q.metrics != nil {
			q.metrics.WorkerTasksProcessed.WithLabelValues(string(env.Type), "retry").Inc()
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		// 重试跳过 uniqueKey 锁检查，确保能够重新入队
		retryEnv := env
		retryEnv.UniqueKey = ""
		if _, eqErr := q.Enqueue(ackCtx, retryEnv, 0); eqErr == nil {
			_ = q.rdb.XAck(ackCtx, streamKey, q.group, msg.ID).Err()
		}
		return
	}

	// 重试耗尽：转入死信流（DLQ）并 ACK 原消息
	q.log.Error("task exhausted retries, moving to DLQ",
		"task_id", env.ID,
		"type", env.Type,
		"attempts", env.Attempt,
		"err", err,
	)
	q.sendToDLQ(ackCtx, env, rawStr, err.Error())
	_ = q.rdb.XAck(ackCtx, streamKey, q.group, msg.ID).Err()
	if env.UniqueKey != "" {
		_ = q.rdb.Del(ackCtx, q.prefix+":uniq:"+env.UniqueKey).Err()
	}
	if q.metrics != nil {
		q.metrics.WorkerTasksProcessed.WithLabelValues(string(env.Type), "dlq").Inc()
	}
}

func (q *RedisStreamQueue) sendToDLQ(ctx context.Context, env domain.TaskEnvelope, raw string, reason string) {
	_ = q.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: q.dlqKey(),
		MaxLen: 10_000,
		Approx: true,
		Values: map[string]any{
			"task_id":   env.ID,
			"type":      string(env.Type),
			"envelope":  raw,
			"error":     reason,
			"failed_at": time.Now().UTC().Format(time.RFC3339),
		},
	}).Err()
}

func (q *RedisStreamQueue) priorityFromKey(stream string) domain.TaskPriority {
	switch {
	case strings.HasSuffix(stream, ":critical"):
		return domain.PriorityCritical
	case strings.HasSuffix(stream, ":low"):
		return domain.PriorityLow
	default:
		return domain.PriorityDefault
	}
}

// =============================================================================
// Redis Pub/Sub 跨进程 Agent 进度通知总线（Worker → Server SSE 毫秒级推送）
// =============================================================================

type RedisProgressNotifier struct {
	rdb    *redis.Client
	prefix string
}

var _ domain.ProgressNotifier = (*RedisProgressNotifier)(nil)

func NewRedisProgressNotifier(rdb *redis.Client, prefix string) *RedisProgressNotifier {
	if strings.TrimSpace(prefix) == "" {
		prefix = "aethergate:agent:events"
	}
	return &RedisProgressNotifier{rdb: rdb, prefix: prefix}
}

func (n *RedisProgressNotifier) channel(runID string) string {
	return n.prefix + ":" + runID
}

func (n *RedisProgressNotifier) Publish(ctx context.Context, notice domain.AgentProgressNotice) error {
	raw, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return n.rdb.Publish(pubCtx, n.channel(notice.RunID), string(raw)).Err()
}

func (n *RedisProgressNotifier) Subscribe(ctx context.Context, runID string) (<-chan domain.AgentProgressNotice, func()) {
	ch := make(chan domain.AgentProgressNotice, 32)
	ps := n.rdb.Subscribe(ctx, n.channel(runID))

	subCtx, cancel := context.WithCancel(ctx)
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cancel()
			_ = ps.Close()
		})
	}

	go func() {
		defer close(ch)
		msgCh := ps.Channel()
		for {
			select {
			case <-subCtx.Done():
				return
			case msg, ok := <-msgCh:
				if !ok {
					return
				}
				var notice domain.AgentProgressNotice
				if err := json.Unmarshal([]byte(msg.Payload), &notice); err != nil {
					continue
				}
				select {
				case ch <- notice:
				default:
					// 通道满时丢弃通知信号（数据库是唯一真相源，SSE 消费端下一次读取会自动补齐全部缺失步骤）
				}
			}
		}
	}()

	return ch, cleanup
}
