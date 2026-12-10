package taskqueue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

func defaultRedisAddr() string {
	if v := os.Getenv("LAB_REDIS_ADDR"); v != "" {
		return v
	}
	return "localhost:6379"
}

// =============================================================================
// 1. 零外部依赖单元测试（无需 Redis，验证切片算法、毒丸 SkipRetry 与瞬时故障重试）
// =============================================================================

func TestUnit_SplitIntoChunks_UTF8Safe(t *testing.T) {
	text := "Go语言在AI网关与RAG检索中兼具高并发与低内存优势"
	chunks := domain.SplitIntoChunks(text, 10)
	if len(chunks) != 3 {
		t.Fatalf("expected 3 chunks, got %d: %v", len(chunks), chunks)
	}
	joined := chunks[0] + chunks[1] + chunks[2]
	if joined != text {
		t.Fatalf("joined chunks mismatch: got %q, want %q", joined, text)
	}
}

func TestUnit_RAGIngestProcessor_RetryAndSkipRetry(t *testing.T) {
	quietLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	proc := NewRAGIngestProcessor(quietLogger)
	ctx := context.Background()

	// 场景 1：模拟瞬时上游 429 抖动 2 次，第 3 次成功
	retryTask, err := NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:      "doc-transient",
		TenantID:   1,
		Title:      "Architecture Guide",
		Content:    "AetherGate 使用 Redis 作业队列异步处理 RAG 文档切片与向量化入库。",
		ChunkSize:  15,
		FailBefore: 2,
	})
	if err != nil {
		t.Fatalf("NewRAGIngestTask: %v", err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		err = proc.ProcessTask(ctx, retryTask)
		if !errors.Is(err, domain.ErrTransientUpstream) {
			t.Fatalf("attempt %d: expected ErrTransientUpstream, got %v", attempt, err)
		}
		if errors.Is(err, asynq.SkipRetry) {
			t.Fatalf("attempt %d: transient error must NOT be wrapped with asynq.SkipRetry", attempt)
		}
	}
	if err := proc.ProcessTask(ctx, retryTask); err != nil {
		t.Fatalf("attempt 3 expected success, got %v", err)
	}
	snap := proc.ResultSnapshot()
	if snap["doc-transient"].Attempts != 3 || snap["doc-transient"].ChunkCount < 2 {
		t.Fatalf("unexpected result snapshot: %+v", snap["doc-transient"])
	}

	// 场景 2：毒丸任务应立刻返回包装了 asynq.SkipRetry 的错误，防止无意义重试
	poisonTask, err := NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:    "doc-poison",
		TenantID: 1,
		Title:    "Corrupted PDF",
		Content:  "broken bytes",
		Poison:   true,
	})
	if err != nil {
		t.Fatalf("NewRAGIngestTask poison: %v", err)
	}
	err = proc.ProcessTask(ctx, poisonTask)
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("expected poison task to wrap asynq.SkipRetry, got %v", err)
	}
}

// =============================================================================
// 2. 真实 Redis 集成测试：验证 Redis Streams PEL 崩溃孤儿接管 + asynq 去重与重试
// =============================================================================

func openRedisForTest(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: defaultRedisAddr()})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		if os.Getenv("REQUIRE_DOCKER") == "1" {
			t.Fatalf("REQUIRE_DOCKER=1 set, but redis unreachable: %v", err)
		}
		t.Skipf("skipping redis integration test (start infra --profile core to run): %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestIntegration_RedisStreams_CrashAndXAutoClaim(t *testing.T) {
	rdb := openRedisForTest(t)
	ctx := context.Background()

	streamKey := fmt.Sprintf("lab:rag:stream:%d", time.Now().UnixNano())
	groupName := "rag-workers"
	t.Cleanup(func() { _ = rdb.Del(context.Background(), streamKey).Err() })

	q := NewStreamsQueue(rdb, streamKey, groupName, 1000)
	if err := q.EnsureGroup(ctx); err != nil {
		t.Fatalf("EnsureGroup: %v", err)
	}

	msgID, err := q.Publish(ctx, domain.RAGIngestPayload{
		DocID:     "doc-orphan-01",
		TenantID:  100,
		Title:     "Crash Recovery Test",
		Content:   "如果 Worker-1 拉走消息后立刻 OOM 崩溃，Redis Streams 的 PEL 必须保住这条任务！",
		ChunkSize: 20,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// 1. Worker-1 拉走任务后“故意崩溃”（不调用 Ack！）
	msgs, err := q.ConsumeNew(ctx, "worker-1-crashed", 1, 500*time.Millisecond)
	if err != nil || len(msgs) != 1 || msgs[0].ID != msgID {
		t.Fatalf("ConsumeNew failed: len=%d err=%v", len(msgs), err)
	}

	pending, err := q.PendingCount(ctx)
	if err != nil || pending != 1 {
		t.Fatalf("expected 1 pending message in PEL after worker-1 crash, got %d (err=%v)", pending, err)
	}

	// 2. 等待超过最小闲置阈值后，健康的 Worker-2 通过 XAUTOCLAIM 接管孤儿消息
	time.Sleep(150 * time.Millisecond)
	reclaimed, err := q.ReclaimOrphans(ctx, "worker-2-healthy", 100*time.Millisecond, 10)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].Payload.DocID != "doc-orphan-01" {
		t.Fatalf("ReclaimOrphans failed: reclaimed=%+v err=%v", reclaimed, err)
	}

	// 3. Worker-2 处理完毕并显式 Ack，PEL 清零
	if err := q.Ack(ctx, reclaimed[0].ID); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	pendingAfter, err := q.PendingCount(ctx)
	if err != nil || pendingAfter != 0 {
		t.Fatalf("expected 0 pending after Ack, got %d (err=%v)", pendingAfter, err)
	}
}

func TestIntegration_Asynq_UniqueDeduplication(t *testing.T) {
	_ = openRedisForTest(t) // 确认 Redis 可达

	client := asynq.NewClient(asynq.RedisClientOpt{Addr: defaultRedisAddr()})
	defer func() { _ = client.Close() }()

	uniqueDocID := fmt.Sprintf("doc-unique-%d", time.Now().UnixNano())
	task, err := NewRAGIngestTask(domain.RAGIngestPayload{
		DocID:    uniqueDocID,
		TenantID: 1,
		Title:    "Dedupe Test",
		Content:  "同一文档短时间内重复点击上传按钮，应被 asynq.Unique 防重拦截",
	})
	if err != nil {
		t.Fatalf("NewRAGIngestTask: %v", err)
	}

	testQueue := fmt.Sprintf("lab_unique_%d", time.Now().UnixNano())
	inspector := asynq.NewInspector(asynq.RedisClientOpt{Addr: defaultRedisAddr()})
	defer func() {
		_ = inspector.DeleteQueue(testQueue, true)
		_ = inspector.Close()
	}()

	// 第一次入队：成功
	if _, err := client.Enqueue(task, asynq.Queue(testQueue), asynq.Unique(30*time.Second)); err != nil {
		t.Fatalf("first Enqueue failed: %v", err)
	}
	// 第二次在 30 秒去重窗口内重复入队：必须返回 asynq.ErrDuplicateTask！
	if _, err := client.Enqueue(task, asynq.Queue(testQueue), asynq.Unique(30*time.Second)); !errors.Is(err, asynq.ErrDuplicateTask) {
		t.Fatalf("expected asynq.ErrDuplicateTask on duplicate enqueue, got %v", err)
	}
}
