package taskqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/golangExpert/lab01-gorm-and-task-queue/internal/domain"
	"github.com/hibiken/asynq"
)

const (
	// TypeRAGIngest 是 asynq 任务类型名，采用 "领域:动作" 命名规范。
	TypeRAGIngest = "rag:document_ingest"

	// 三级权重队列（对应 asynq.Config{Queues: ...}）。
	QueueCritical = "critical" // 例如：付费企业客户实时上传文档 / Agent 交互步进
	QueueDefault  = "default"  // 例如：常规知识库文档切片
	QueueLow      = "low"      // 例如：历史冷数据批量重建索引
)

// NewRAGIngestTask 构造带标准序列化载荷的 asynq.Task。
func NewRAGIngestTask(p domain.RAGIngestPayload) (*asynq.Task, error) {
	if err := p.Validate(); err != nil && !p.Poison {
		// 注意：实验模式允许构造 Poison 任务以演示 Worker 侧捕获 asynq.SkipRetry；
		// 正常生产入队前应拦截一切非法参数，避免浪费 Redis 内存和网络开销。
		return nil, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshal rag ingest payload: %w", err)
	}
	return asynq.NewTask(TypeRAGIngest, raw), nil
}

// IngestResult 记录已成功处理的文档切片结果，便于实验观察与单元测试断言。
type IngestResult struct {
	DocID       string
	Attempts    int
	ChunkCount  int
	FirstChunk  string
}

// RAGIngestProcessor 实现 asynq.Handler，演示生产级任务处理器的四大规范：
// 1. 反序列化与不可修复参数错误包装 asynq.SkipRetry，避免毒丸任务浪费重试配额；
// 2. 瞬时上游抖动返回普通 error，交给 asynq 指数退避重试；
// 3. 处理逻辑尊重 ctx.Done()，保障进程优雅停机或任务超时能及时退出；
// 4. 并发安全状态跟踪，无任何数据竞态。
type RAGIngestProcessor struct {
	logger   *slog.Logger
	mu       sync.Mutex
	attempts map[string]int
	results  map[string]IngestResult
}

func NewRAGIngestProcessor(logger *slog.Logger) *RAGIngestProcessor {
	if logger == nil {
		logger = slog.Default()
	}
	return &RAGIngestProcessor{
		logger:   logger,
		attempts: make(map[string]int),
		results:  make(map[string]IngestResult),
	}
}

func (p *RAGIngestProcessor) ProcessTask(ctx context.Context, t *asynq.Task) error {
	var payload domain.RAGIngestPayload
	if err := json.Unmarshal(t.Payload(), &payload); err != nil {
		// JSON 都解不开，重试 100 次也必败 -> 立刻 SkipRetry 直接进入 Archive 死信归档！
		return fmt.Errorf("unmarshal payload: %v: %w", err, asynq.SkipRetry)
	}

	if err := payload.Validate(); err != nil {
		if errors.Is(err, domain.ErrPermanentPayload) {
			p.logger.Warn("permanent invalid payload, skipping retries",
				"doc_id", payload.DocID, "err", err)
			return fmt.Errorf("%v: %w", err, asynq.SkipRetry)
		}
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	p.mu.Lock()
	p.attempts[payload.DocID]++
	attempt := p.attempts[payload.DocID]
	p.mu.Unlock()

	// 模拟上游 Embedding API 临时 429/503 抖动：前 FailBefore 次故意失败触发退避重试
	if attempt <= payload.FailBefore {
		p.logger.Warn("simulated transient embedding upstream error, will retry",
			"doc_id", payload.DocID,
			"attempt", attempt,
			"fail_before", payload.FailBefore,
		)
		return fmt.Errorf("%w: embedding API 429 on attempt %d", domain.ErrTransientUpstream, attempt)
	}

	chunks := domain.SplitIntoChunks(payload.Content, payload.ChunkSize)
	first := ""
	if len(chunks) > 0 {
		first = chunks[0]
	}

	p.mu.Lock()
	p.results[payload.DocID] = IngestResult{
		DocID:      payload.DocID,
		Attempts:   attempt,
		ChunkCount: len(chunks),
		FirstChunk: first,
	}
	p.mu.Unlock()

	p.logger.Info("RAG document ingested and chunked successfully",
		"doc_id", payload.DocID,
		"tenant_id", payload.TenantID,
		"attempt", attempt,
		"chunks", len(chunks),
	)
	return nil
}

// ResultSnapshot 返回已完成任务的只读快照，方便断言或输出汇总。
func (p *RAGIngestProcessor) ResultSnapshot() map[string]IngestResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]IngestResult, len(p.results))
	for k, v := range p.results {
		out[k] = v
	}
	return out
}

// AttemptCount 返回某文档累计尝试执行的次数。
func (p *RAGIngestProcessor) AttemptCount(docID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts[docID]
}
