package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/taskqueue"
	"github.com/hibiken/asynq"
)

func main() {
	defaultRedis := os.Getenv("LAB_REDIS_ADDR")
	if defaultRedis == "" {
		defaultRedis = "localhost:6379"
	}
	redisAddr := flag.String("redis", defaultRedis, "Redis 地址（默认连接 infra/ 的 gx-redis :6379）")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	redisOpt := asynq.RedisClientOpt{Addr: *redisAddr}

	fmt.Println("==================================================================")
	fmt.Println("  Stage 4A Mini-Lab 1B：asynq 多优先级队列 + 去重 + 退避重试 + 归档")
	fmt.Println("==================================================================")

	inspector := asynq.NewInspector(redisOpt)
	defer func() { _ = inspector.Close() }()

	// 先清空旧实验队列，确保每次运行现象干净一致
	for _, q := range []string{taskqueue.QueueCritical, taskqueue.QueueDefault, taskqueue.QueueLow} {
		_ = inspector.DeleteQueue(q, true)
	}

	proc := taskqueue.NewRAGIngestProcessor(logger)

	// 1. 启动 asynq Worker Server（配置加权优先级队列 + 快速实验退避间隔 + 优雅停机超时）
	srv := asynq.NewServer(redisOpt, asynq.Config{
		Concurrency: 4,
		Queues: map[string]int{
			taskqueue.QueueCritical: 6, // 60% 调度权重：高优实时任务
			taskqueue.QueueDefault:  3, // 30% 调度权重：常规文档入库
			taskqueue.QueueLow:      1, // 10% 调度权重：批量冷数据（保证不会彻底饿死）
		},
		// 生产环境通常使用默认指数退避（几秒~几小时）；本实验缩短为 1s*n 便于 10 秒内亲眼看完整流程！
		RetryDelayFunc: func(n int, _ error, _ *asynq.Task) time.Duration {
			return time.Duration(n) * time.Second
		},
		ShutdownTimeout: 5 * time.Second,
		ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, task *asynq.Task, err error) {
			retried, _ := asynq.GetRetryCount(ctx)
			maxRetry, _ := asynq.GetMaxRetry(ctx)
			logger.Warn("asynq task failed", "type", task.Type(), "retried", retried, "max_retry", maxRetry, "err", err)
		}),
	})

	mux := asynq.NewServeMux()
	mux.Handle(taskqueue.TypeRAGIngest, proc)

	if err := srv.Start(mux); err != nil {
		log.Fatalf("❌ 启动 asynq Server 失败（请确认 infra/ Redis :6379 已启动）: %v", err)
	}

	// 2. 通过 asynq Client 投递 4 类典型作业
	client := asynq.NewClient(redisOpt)
	defer func() { _ = client.Close() }()

	// 任务 1：高优先级正常文档 + 30 秒防重窗口
	t1, _ := taskqueue.NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:     "doc-vip-001",
		TenantID:  1,
		Title:     "企业架构规范",
		Content:   "AetherGate 网关通过 Redis 作业队列解耦文档切片与向量化，确保上传接口毫秒级返回。",
		ChunkSize: 18,
	})
	info1, err := client.Enqueue(t1, asynq.Queue(taskqueue.QueueCritical), asynq.MaxRetry(3), asynq.Unique(30*time.Second))
	if err != nil {
		log.Fatalf("enqueue t1 failed: %v", err)
	}
	fmt.Printf("-> 已入队 [critical] doc-vip-001 (TaskID=%s)\n", info1.ID)

	// 任务 1 重复投递：验证 asynq.Unique 防重保护
	_, dupErr := client.Enqueue(t1, asynq.Queue(taskqueue.QueueCritical), asynq.Unique(30*time.Second))
	if errors.Is(dupErr, asynq.ErrDuplicateTask) {
		fmt.Println("-> ✅ 重复投递 doc-vip-001 已被 asynq.Unique 精准拦截（ErrDuplicateTask）！")
	}

	// 任务 2：模拟上游 Embedding API 临时抖动（前 2 次返回 429 失败，第 3 次成功）
	t2, _ := taskqueue.NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:      "doc-flaky-002",
		TenantID:   2,
		Title:      "弹性重试演示文档",
		Content:    "瞬时网络超时与 429 限流属于可重试错误，作业队列会自动转入 retry ZSET 按退避时间重投。",
		ChunkSize:  20,
		FailBefore: 2,
	})
	if _, err := client.Enqueue(t2, asynq.Queue(taskqueue.QueueDefault), asynq.MaxRetry(3)); err != nil {
		log.Fatalf("enqueue t2 failed: %v", err)
	}
	fmt.Println("-> 已入队 [default]  doc-flaky-002（前 2 次故意失败，验证自动重试）")

	// 任务 3：毒丸任务（不可修复格式损坏 -> Worker 返回 asynq.SkipRetry 直接进 Archive 死信归档）
	t3, _ := taskqueue.NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:    "doc-poison-003",
		TenantID: 3,
		Title:    "损坏文件",
		Content:  "corrupted",
		Poison:   true,
	})
	if _, err := client.Enqueue(t3, asynq.Queue(taskqueue.QueueLow), asynq.MaxRetry(5)); err != nil {
		log.Fatalf("enqueue t3 failed: %v", err)
	}
	fmt.Println("-> 已入队 [low]      doc-poison-003（毒丸任务，应跳过 5 次重试直接进入 Archive 归档）")

	// 3. 轮询等待任务收敛（最长 12 秒）
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		snap := proc.ResultSnapshot()
		lowInfo, _ := inspector.GetQueueInfo(taskqueue.QueueLow)
		if _, ok1 := snap["doc-vip-001"]; ok1 {
			if _, ok2 := snap["doc-flaky-002"]; ok2 {
				if lowInfo != nil && lowInfo.Archived >= 1 {
					break
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}

	// 4. 打印各队列状态与处理结果汇总
	fmt.Println("\n--- 执行结果汇总 ---")
	for docID, res := range proc.ResultSnapshot() {
		fmt.Printf("  ✅ 文档 %-14s | 尝试次数=%d | 切片数=%d | 首片=%q\n",
			docID, res.Attempts, res.ChunkCount, res.FirstChunk)
	}

	fmt.Println("\n--- Redis 队列实时观测（asynq.Inspector）---")
	for _, q := range []string{taskqueue.QueueCritical, taskqueue.QueueDefault, taskqueue.QueueLow} {
		qInfo, err := inspector.GetQueueInfo(q)
		if err != nil {
			continue
		}
		fmt.Printf("  Queue=%-8s | Pending=%d | Active=%d | Retry=%d | Archived(死信)=%d | Processed=%d\n",
			qInfo.Queue, qInfo.Pending, qInfo.Active, qInfo.Retry, qInfo.Archived, qInfo.Processed)
	}

	// 5. 优雅停机：等待正在执行的 Handler 完成再关闭 Redis 连接
	fmt.Println("\n-> 正在优雅停机（srv.Shutdown）...")
	srv.Shutdown()
	fmt.Println("✅ asynq 演示圆满完成！")
}
