package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
)

const (
	MaxDocumentBytes = 512 * 1024 // 单文档最大 512KB，防止大文件撑爆内存
	DefaultRRFK      = 60         // 工业界标准 RRF 平滑常数 k=60
)

// Service 编排企业级 RAG 的离线异步入库流水线与在线 RRF 混合检索流水线。
type Service struct {
	repo     domain.RAGRepository
	queue    domain.TaskQueue
	embedder Embedder
	metrics  *telemetry.Metrics
	log      *slog.Logger
	opts     ChunkOptions
}

// NewService 构建 RAG 服务（显式手动依赖注入）。
func NewService(
	repo domain.RAGRepository,
	queue domain.TaskQueue,
	embedder Embedder,
	metrics *telemetry.Metrics,
	log *slog.Logger,
) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		repo:     repo,
		queue:    queue,
		embedder: embedder,
		metrics:  metrics,
		log:      log,
		opts:     DefaultChunkOptions(),
	}
}

// UploadDocument 校验文档并落库（PENDING），随后异步投入 Redis/内存作业队列，API 秒回 202 Accepted。
// 幂等保证：同租户重复上传完全相同的标题与内容，将复用既有文档记录，避免重复消耗 Embedding 费用。
func (s *Service) UploadDocument(ctx context.Context, tenantID, title, source, content string) (domain.KnowledgeDocument, bool, error) {
	tenantID = strings.TrimSpace(tenantID)
	title = strings.TrimSpace(title)
	source = strings.TrimSpace(source)
	content = strings.TrimSpace(content)

	if tenantID == "" {
		return domain.KnowledgeDocument{}, false, fmt.Errorf("%w: tenant_id is required", domain.ErrInvalidArgument)
	}
	if title == "" {
		return domain.KnowledgeDocument{}, false, fmt.Errorf("%w: title is required", domain.ErrInvalidArgument)
	}
	if content == "" {
		return domain.KnowledgeDocument{}, false, fmt.Errorf("%w: content is required", domain.ErrInvalidArgument)
	}
	if len(content) > MaxDocumentBytes {
		return domain.KnowledgeDocument{}, false, fmt.Errorf("%w: content exceeds %d bytes", domain.ErrInvalidArgument, MaxDocumentBytes)
	}
	if !utf8.ValidString(content) || !utf8.ValidString(title) {
		return domain.KnowledgeDocument{}, false, fmt.Errorf("%w: title and content must be valid UTF-8", domain.ErrInvalidArgument)
	}
	if source == "" {
		source = "upload"
	}

	doc := domain.KnowledgeDocument{
		ID:          "doc-" + uuid.NewString()[:12],
		TenantID:    tenantID,
		Title:       title,
		Source:      source,
		Content:     content,
		ContentHash: domain.HashDocumentContent(title, content),
		Status:      domain.DocStatusPending,
	}

	saved, created, err := s.repo.CreateOrGetDocument(ctx, doc)
	if err != nil {
		return domain.KnowledgeDocument{}, false, err
	}

	// 新文档或先前入库失败的文档，投递异步切片与向量化任务
	if (created || saved.Status == domain.DocStatusFailed) && s.queue != nil {
		if saved.Status == domain.DocStatusFailed {
			_ = s.repo.UpdateDocumentStatus(ctx, saved.ID, domain.DocStatusPending, 0, "")
			saved.Status = domain.DocStatusPending
			saved.ErrorMessage = ""
		}
		payloadBytes, _ := json.Marshal(domain.RAGIngestPayload{
			TenantID:   saved.TenantID,
			DocumentID: saved.ID,
		})
		_, qErr := s.queue.Enqueue(ctx, domain.TaskEnvelope{
			ID:         "task-rag-" + saved.ID,
			Type:       domain.TaskTypeRAGIngest,
			Priority:   domain.PriorityDefault,
			UniqueKey:  "rag:ingest:" + saved.ID,
			Payload:    payloadBytes,
			MaxRetries: 3,
			EnqueuedAt: time.Now().UTC(),
		}, 5*time.Minute)
		if qErr != nil {
			_ = s.repo.UpdateDocumentStatus(ctx, saved.ID, domain.DocStatusFailed, 0, "enqueue failed: "+qErr.Error())
			return saved, created, fmt.Errorf("enqueue rag ingest task: %w", qErr)
		}
	}

	return saved, created, nil
}

// ProcessIngestJob 由异步 Worker 调用：完成文档状态流转 → Markdown 切片 → 批量 Embedding → 事务落盘 READY。
func (s *Service) ProcessIngestJob(ctx context.Context, tenantID, docID string) error {
	start := time.Now()
	doc, err := s.repo.GetDocument(ctx, tenantID, docID)
	if err != nil {
		return err
	}
	// 幂等保护：如果文档已经 READY，直接跳过，避免队列重放重复刷 Embedding API
	if doc.Status == domain.DocStatusReady && doc.ChunkCount > 0 {
		s.log.Info("rag ingest skipped (already READY)", "doc_id", docID, "tenant_id", tenantID)
		return nil
	}

	if err := s.repo.UpdateDocumentStatus(ctx, doc.ID, domain.DocStatusProcessing, 0, ""); err != nil {
		return err
	}

	chunks := ChunkMarkdown(doc.TenantID, doc.ID, doc.Title, doc.Content, s.opts)
	if len(chunks) == 0 {
		errMsg := "document produced 0 non-empty chunks"
		_ = s.repo.UpdateDocumentStatus(ctx, doc.ID, domain.DocStatusFailed, 0, errMsg)
		return fmt.Errorf("%w: %s", domain.ErrInvalidArgument, errMsg)
	}

	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Content
	}

	vectors, err := s.embedder.Embed(ctx, texts)
	if err != nil {
		_ = s.repo.UpdateDocumentStatus(ctx, doc.ID, domain.DocStatusFailed, 0, truncateErr(err.Error(), 500))
		if s.metrics != nil {
			s.metrics.RAGIngestTotal.WithLabelValues("failed").Inc()
		}
		return fmt.Errorf("embed document %s: %w", doc.ID, err)
	}
	if len(vectors) != len(chunks) {
		errMsg := fmt.Sprintf("embedding count mismatch: want %d got %d", len(chunks), len(vectors))
		_ = s.repo.UpdateDocumentStatus(ctx, doc.ID, domain.DocStatusFailed, 0, errMsg)
		return fmt.Errorf("%s", errMsg)
	}
	for i := range chunks {
		chunks[i].Embedding = vectors[i]
	}

	if err := s.repo.ReplaceDocumentChunks(ctx, doc.ID, chunks); err != nil {
		_ = s.repo.UpdateDocumentStatus(ctx, doc.ID, domain.DocStatusFailed, 0, truncateErr(err.Error(), 500))
		if s.metrics != nil {
			s.metrics.RAGIngestTotal.WithLabelValues("failed").Inc()
		}
		return fmt.Errorf("persist chunks for %s: %w", doc.ID, err)
	}

	if s.metrics != nil {
		s.metrics.RAGIngestTotal.WithLabelValues("ready").Inc()
		s.metrics.RAGChunksCreated.Add(float64(len(chunks)))
	}
	s.log.Info("rag document ingested",
		"doc_id", doc.ID,
		"tenant_id", doc.TenantID,
		"chunks", len(chunks),
		"elapsed_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

// Search 执行严格多租户隔离的“语义向量 + 全文检索 + RRF 融合”混合召回。
func (s *Service) Search(ctx context.Context, tenantID, queryText string, topK int) ([]domain.HybridSearchHit, error) {
	start := time.Now()
	tenantID = strings.TrimSpace(tenantID)
	queryText = strings.TrimSpace(queryText)

	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required for RAG search", domain.ErrInvalidArgument)
	}
	if queryText == "" {
		return nil, fmt.Errorf("%w: query is required", domain.ErrInvalidArgument)
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 20 {
		topK = 20
	}

	vecs, err := s.embedder.Embed(ctx, []string{queryText})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	if len(vecs) == 0 {
		return nil, fmt.Errorf("embed query returned empty vector")
	}

	hits, err := s.repo.HybridSearch(ctx, domain.HybridSearchQuery{
		TenantID:       tenantID,
		QueryText:      queryText,
		SearchText:     BuildSearchText(queryText),
		QueryEmbedding: vecs[0],
		TopK:           topK,
		RRFK:           DefaultRRFK,
		VectorWeight:   1.0,
		FullTextWeight: 1.0,
	})
	if s.metrics != nil {
		s.metrics.RAGSearchDuration.Observe(time.Since(start).Seconds())
	}
	return hits, err
}

func (s *Service) GetDocument(ctx context.Context, tenantID, docID string) (domain.KnowledgeDocument, error) {
	return s.repo.GetDocument(ctx, tenantID, docID)
}

func (s *Service) ListDocuments(ctx context.Context, tenantID string, limit int) ([]domain.KnowledgeDocument, error) {
	return s.repo.ListDocuments(ctx, tenantID, limit)
}

func truncateErr(s string, maxRunes int) string {
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "..."
}
