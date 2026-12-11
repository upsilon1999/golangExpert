package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// DocumentStatus 表示 RAG 文档异步入库流水线的状态机阶段。
type DocumentStatus string

const (
	DocStatusPending    DocumentStatus = "PENDING"
	DocStatusProcessing DocumentStatus = "PROCESSING"
	DocStatusReady      DocumentStatus = "READY"
	DocStatusFailed     DocumentStatus = "FAILED"
)

// KnowledgeDocument 是企业级 RAG 知识库的文档领域实体（零 GORM Tag 污染）。
type KnowledgeDocument struct {
	ID           string         `json:"id"`
	TenantID     string         `json:"tenant_id"`
	Title        string         `json:"title"`
	Source       string         `json:"source"`
	Content      string         `json:"content,omitempty"`
	ContentHash  string         `json:"content_hash"`
	Status       DocumentStatus `json:"status"`
	ChunkCount   int            `json:"chunk_count"`
	ErrorMessage string         `json:"error_message,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// DocumentChunk 表示经 Markdown 章节感知与 UTF-8 安全切分后的单个知识切片。
type DocumentChunk struct {
	ID           int64     `json:"id"`
	DocumentID   string    `json:"document_id"`
	TenantID     string    `json:"tenant_id"`
	ChunkIndex   int       `json:"chunk_index"`
	SectionTitle string    `json:"section_title"`
	Content      string    `json:"content"`
	SearchText   string    `json:"-"` // 仅供全文 GIN 索引检索使用，不对外冗余暴露
	TokenCount   int       `json:"token_count"`
	Embedding    []float32 `json:"-"` // 384 维归一化语义向量
	CreatedAt    time.Time `json:"created_at"`
}

// HybridSearchQuery 定义单次混合召回的参数契约（必须强制绑定 TenantID 防越权）。
type HybridSearchQuery struct {
	TenantID       string
	QueryText      string
	SearchText     string    // 经过中英双语分词预处理后的全文检索词串
	QueryEmbedding []float32 // Query 的语义向量
	TopK           int       // 最终返回条数（默认 5）
	RRFK           int       // RRF 融合平滑常数（行业默认 60）
	VectorWeight   float64   // 向量路权重（默认 1.0）
	FullTextWeight float64   // 全文路权重（默认 1.0）
}

// HybridSearchHit 是单条 RRF 混合检索命中结果，携带可观测的双路排名与文档溯源信息。
type HybridSearchHit struct {
	ChunkID          int64   `json:"chunk_id"`
	DocumentID       string  `json:"document_id"`
	DocumentTitle    string  `json:"document_title"`
	ChunkIndex       int     `json:"chunk_index"`
	SectionTitle     string  `json:"section_title"`
	Content          string  `json:"content"`
	VectorRank       int     `json:"vector_rank,omitempty"`   // 0 表示未进入向量路 Top-N
	FullTextRank     int     `json:"fulltext_rank,omitempty"` // 0 表示未进入全文路 Top-N
	CosineSimilarity float64 `json:"cosine_similarity,omitempty"`
	RRFScore         float64 `json:"rrf_score"`
}

// HashDocumentContent 计算文档内容 SHA-256 摘要，用于同租户上传幂等去重。
func HashDocumentContent(title, content string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(strings.TrimSpace(title)))
	_, _ = h.Write([]byte("\n---\n"))
	_, _ = h.Write([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(h.Sum(nil))
}

// RAGRepository 定义知识库文档与混合检索仓储契约（倒置依赖：领域层定义，gormrepo / memrepo 实现）。
type RAGRepository interface {
	// CreateOrGetDocument 幂等创建文档：若同租户已存在相同 content_hash，则返回已有文档且 created=false。
	CreateOrGetDocument(ctx context.Context, doc KnowledgeDocument) (saved KnowledgeDocument, created bool, err error)
	GetDocument(ctx context.Context, tenantID, docID string) (KnowledgeDocument, error)
	ListDocuments(ctx context.Context, tenantID string, limit int) ([]KnowledgeDocument, error)
	UpdateDocumentStatus(ctx context.Context, docID string, status DocumentStatus, chunkCount int, errMsg string) error
	// ReplaceDocumentChunks 在单个事务内清空旧切片、写入新切片并将文档标记为 READY（保证重入幂等）。
	ReplaceDocumentChunks(ctx context.Context, docID string, chunks []DocumentChunk) error
	// HybridSearch 执行租户隔离的 Vector + FullText RRF 混合召回。
	HybridSearch(ctx context.Context, q HybridSearchQuery) ([]HybridSearchHit, error)
}
