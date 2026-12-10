package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/taskqueue"
	"github.com/redis/go-redis/v9"
)

func main() {
	defaultRedis := os.Getenv("LAB_REDIS_ADDR")
	if defaultRedis == "" {
		defaultRedis = "localhost:6379"
	}
	redisAddr := flag.String("redis", defaultRedis, "Redis 地址（默认连接 infra/ 的 gx-redis :6379）")
	flag.Parse()

	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{Addr: *redisAddr})
	defer func() { _ = rdb.Close() }()

	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("❌ 连接 Redis 失败（请确认 infra/ 运行了 docker compose --profile core up -d）: %v", err)
	}

	streamKey := fmt.Sprintf("lab:streams:rag:%d", time.Now().Unix())
	groupName := "rag-chunker-group"
	defer func() { _ = rdb.Del(context.Background(), streamKey).Err() }()

	q := taskqueue.NewStreamsQueue(rdb, streamKey, groupName, 5000)
	if err := q.EnsureGroup(ctx); err != nil {
		log.Fatalf("EnsureGroup failed: %v", err)
	}

	fmt.Println("==================================================================")
	fmt.Println("  Stage 4A Mini-Lab 1C：Redis Streams PEL 崩溃孤儿接管（XAUTOCLAIM）")
	fmt.Println("==================================================================")

	// 1. XADD 投递一条文档处理作业
	msgID, err := q.Publish(ctx, domain.RAGIngestPayload{
		DocID:     "doc-stream-crash-01",
		TenantID:  9,
		Title:     "崩溃恢复测试文档",
		Content:   "裸 Redis LIST 的 BLPOP 一旦出队就删除，进程崩溃会永久丢任务；Redis Streams 靠 PEL + XAUTOCLAIM 兜底！",
		ChunkSize: 22,
	})
	if err != nil {
		log.Fatalf("Publish failed: %v", err)
	}
	fmt.Printf("[1] Producer XADD 发布成功：Stream=%s, MessageID=%s\n", streamKey, msgID)

	// 2. Worker-1 拉走消息后模拟 OOM 崩溃（故意不调用 XACK！）
	msgs, err := q.ConsumeNew(ctx, "worker-1", 1, time.Second)
	if err != nil || len(msgs) != 1 {
		log.Fatalf("Worker-1 ConsumeNew failed: len=%d err=%v", len(msgs), err)
	}
	fmt.Printf("[2] Worker-1 拉取到消息 ID=%s (doc=%s)，处理到一半突然 OOM 崩溃（未 XACK）！\n",
		msgs[0].ID, msgs[0].Payload.DocID)

	pendingBefore, _ := q.PendingCount(ctx)
	fmt.Printf("[3] 此时查看 XPENDING：消费者组 PEL 中仍有 %d 条未确认孤儿消息，任务毫发无损！\n", pendingBefore)

	// 3. 模拟超时后，健康的 Worker-2 执行 XAUTOCLAIM 接管孤儿消息
	fmt.Println("[4] 等待 300ms 模拟孤儿闲置超时，由健康的 Worker-2 调用 XAUTOCLAIM 接管...")
	time.Sleep(300 * time.Millisecond)

	reclaimed, err := q.ReclaimOrphans(ctx, "worker-2", 200*time.Millisecond, 10)
	if err != nil || len(reclaimed) != 1 {
		log.Fatalf("XAUTOCLAIM failed: len=%d err=%v", len(reclaimed), err)
	}
	chunks := domain.SplitIntoChunks(reclaimed[0].Payload.Content, reclaimed[0].Payload.ChunkSize)
	fmt.Printf("[5] ✅ Worker-2 成功抢救孤儿消息 ID=%s，完成文档切片（共 %d 片）！\n", reclaimed[0].ID, len(chunks))

	// 4. 真正落库完成后再执行 XACK
	if err := q.Ack(ctx, reclaimed[0].ID); err != nil {
		log.Fatalf("Ack failed: %v", err)
	}
	pendingAfter, _ := q.PendingCount(ctx)
	fmt.Printf("[6] Worker-2 调用 XACK 确认完毕！当前 XPENDING = %d（零丢单闭环达成）\n", pendingAfter)
}
