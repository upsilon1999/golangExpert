package gormrepo

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// =============================================================================
// 未导出持久化对象（PO）：严格隔离 GORM Tag 在 gormrepo 包内
// =============================================================================

type knowledgeDocumentModel struct {
	ID           string    `gorm:"column:id;primaryKey"`
	TenantID     string    `gorm:"column:tenant_id;not null"`
	Title        string    `gorm:"column:title;not null"`
	Source       string    `gorm:"column:source;not null"`
	Content      string    `gorm:"column:content;not null"`
	ContentHash  string    `gorm:"column:content_hash;not null"`
	Status       string    `gorm:"column:status;not null"`
	ChunkCount   int       `gorm:"column:chunk_count;not null"`
	ErrorMessage string    `gorm:"column:error_message;not null"`
	CreatedAt    time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt    time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

func (knowledgeDocumentModel) TableName() string { return "knowledge_documents" }

func (m knowledgeDocumentModel) toDomain() domain.KnowledgeDocument {
	return domain.KnowledgeDocument{
		ID:           m.ID,
		TenantID:     m.TenantID,
		Title:        m.Title,
		Source:       m.Source,
		Content:      m.Content,
		ContentHash:  m.ContentHash,
		Status:       domain.DocumentStatus(m.Status),
		ChunkCount:   m.ChunkCount,
		ErrorMessage: m.ErrorMessage,
		CreatedAt:    m.CreatedAt,
		UpdatedAt:    m.UpdatedAt,
	}
}

// RAGRepo 实现 domain.RAGRepository：
// 完美诠释“80% GORM 增删改查 + 20% 原生 SQL 逃生舱（pgvector HNSW + tsvector GIN 单 SQL RRF 融合）”。
type RAGRepo struct {
	db *gorm.DB
}

var _ domain.RAGRepository = (*RAGRepo)(nil)

func NewRAGRepo(db *gorm.DB) *RAGRepo {
	return &RAGRepo{db: db}
}

func (r *RAGRepo) CreateOrGetDocument(ctx context.Context, doc domain.KnowledgeDocument) (domain.KnowledgeDocument, bool, error) {
	now := time.Now().UTC()
	po := knowledgeDocumentModel{
		ID:           doc.ID,
		TenantID:     doc.TenantID,
		Title:        doc.Title,
		Source:       doc.Source,
		Content:      doc.Content,
		ContentHash:  doc.ContentHash,
		Status:       string(doc.Status),
		ChunkCount:   doc.ChunkCount,
		ErrorMessage: doc.ErrorMessage,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	res := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "content_hash"}},
			DoNothing: true,
		}).
		Create(&po)
	if res.Error != nil {
		return domain.KnowledgeDocument{}, false, mapErr(res.Error)
	}
	if res.RowsAffected > 0 {
		return po.toDomain(), true, nil
	}

	// 同租户已上传过完全相同的文档（内容哈希命中）：幂等返回原记录
	var existing knowledgeDocumentModel
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND content_hash = ?", doc.TenantID, doc.ContentHash).
		Take(&existing).Error; err != nil {
		return domain.KnowledgeDocument{}, false, mapErr(err)
	}
	return existing.toDomain(), false, nil
}

func (r *RAGRepo) GetDocument(ctx context.Context, tenantID, docID string) (domain.KnowledgeDocument, error) {
	var po knowledgeDocumentModel
	q := r.db.WithContext(ctx).Where("id = ?", docID)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Take(&po).Error; err != nil {
		return domain.KnowledgeDocument{}, mapErr(err)
	}
	return po.toDomain(), nil
}

func (r *RAGRepo) ListDocuments(ctx context.Context, tenantID string, limit int) ([]domain.KnowledgeDocument, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var rows []knowledgeDocumentModel
	// 列表接口显式省略超长 content 大字段，避免列表查询把几 MB 原文全部拉进内存！
	q := r.db.WithContext(ctx).
		Select("id, tenant_id, title, source, content_hash, status, chunk_count, error_message, created_at, updated_at").
		Order("created_at DESC").
		Limit(limit)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.KnowledgeDocument, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

func (r *RAGRepo) UpdateDocumentStatus(ctx context.Context, docID string, status domain.DocumentStatus, chunkCount int, errMsg string) error {
	// 始终使用 map[string]any 避免 GORM 忽略 chunkCount=0 或 errMsg="" 等零值！
	res := r.db.WithContext(ctx).
		Model(&knowledgeDocumentModel{}).
		Where("id = ?", docID).
		Updates(map[string]any{
			"status":        string(status),
			"chunk_count":   chunkCount,
			"error_message": errMsg,
			"updated_at":    time.Now().UTC(),
		})
	if res.Error != nil {
		return mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// ReplaceDocumentChunks 在显式事务内先删旧切片、批量插入新向量切片、再原子更新文档为 READY。
func (r *RAGRepo) ReplaceDocumentChunks(ctx context.Context, docID string, chunks []domain.DocumentChunk) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`DELETE FROM document_chunks WHERE document_id = ?`, docID).Error; err != nil {
			return mapErr(err)
		}

		const insertSQL = `
			INSERT INTO document_chunks
				(document_id, tenant_id, chunk_index, section_title, content, search_text, token_count, embedding, created_at)
			VALUES
				(?, ?, ?, ?, ?, ?, ?, CAST(? AS vector), NOW())
		`
		for _, c := range chunks {
			vecLit := formatVectorLiteral(c.Embedding)
			if err := tx.Exec(insertSQL,
				c.DocumentID,
				c.TenantID,
				c.ChunkIndex,
				c.SectionTitle,
				c.Content,
				c.SearchText,
				c.TokenCount,
				vecLit,
			).Error; err != nil {
				return mapErr(err)
			}
		}

		res := tx.Model(&knowledgeDocumentModel{}).
			Where("id = ?", docID).
			Updates(map[string]any{
				"status":        string(domain.DocStatusReady),
				"chunk_count":   len(chunks),
				"error_message": "",
				"updated_at":    time.Now().UTC(),
			})
		if res.Error != nil {
			return mapErr(res.Error)
		}
		if res.RowsAffected == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

type hybridSearchRow struct {
	ChunkID          int64   `gorm:"column:chunk_id"`
	DocumentID       string  `gorm:"column:document_id"`
	DocumentTitle    string  `gorm:"column:document_title"`
	ChunkIndex       int     `gorm:"column:chunk_index"`
	SectionTitle     string  `gorm:"column:section_title"`
	Content          string  `gorm:"column:content"`
	VectorRank       int     `gorm:"column:vector_rank"`
	FullTextRank     int     `gorm:"column:fulltext_rank"`
	CosineSimilarity float64 `gorm:"column:cosine_similarity"`
	RRFScore         float64 `gorm:"column:rrf_score"`
}

// HybridSearch 使用原生 PostgreSQL 单 SQL CTE 执行双路混合召回 + RRF 融合排序：
//   - 路 1（vector_search）：pgvector HNSW 余弦距离 (<=>) 召回 Top-N（强制 WHERE tenant_id = ? 防越权）；
//   - 路 2（fts_search）：PostgreSQL GIN 倒排索引 plainto_tsquery('simple', search_text) 精准词法召回 Top-N；
//   - 融合（FULL OUTER JOIN）：RRF = w_vec / (k + v_rank) + w_fts / (k + f_rank)；
//   - 防多租户后过滤召回饥饿：事务内调高 SET LOCAL hnsw.ef_search = 80 并放大单路候选池至 max(topK*4, 20)。
func (r *RAGRepo) HybridSearch(ctx context.Context, q domain.HybridSearchQuery) ([]domain.HybridSearchHit, error) {
	topK := q.TopK
	if topK <= 0 {
		topK = 5
	}
	candidateLimit := topK * 4
	if candidateLimit < 20 {
		candidateLimit = 20
	}
	rrfK := q.RRFK
	if rrfK <= 0 {
		rrfK = 60
	}
	vecWeight := q.VectorWeight
	if vecWeight <= 0 {
		vecWeight = 1.0
	}
	ftsWeight := q.FullTextWeight
	if ftsWeight <= 0 {
		ftsWeight = 1.0
	}

	vecLit := formatVectorLiteral(q.QueryEmbedding)
	orTSQuery := buildSafeORTSQuery(q.SearchText)

	const hybridSQL = `
		WITH vector_search AS (
			SELECT
				c.id AS chunk_id,
				ROW_NUMBER() OVER (ORDER BY c.embedding <=> CAST(? AS vector) ASC) AS v_rank,
				1.0 - (c.embedding <=> CAST(? AS vector)) AS cosine_sim
			FROM document_chunks c
			JOIN knowledge_documents d ON d.id = c.document_id
			WHERE c.tenant_id = ? AND d.status = 'READY'
			ORDER BY c.embedding <=> CAST(? AS vector) ASC
			LIMIT ?
		),
		fts_search AS (
			SELECT
				c.id AS chunk_id,
				ROW_NUMBER() OVER (
					ORDER BY ts_rank_cd(to_tsvector('simple', c.search_text), to_tsquery('simple', ?)) DESC
				) AS f_rank
			FROM document_chunks c
			JOIN knowledge_documents d ON d.id = c.document_id
			WHERE c.tenant_id = ?
			  AND d.status = 'READY'
			  AND ? <> ''
			  AND to_tsvector('simple', c.search_text) @@ to_tsquery('simple', ?)
			ORDER BY ts_rank_cd(to_tsvector('simple', c.search_text), to_tsquery('simple', ?)) DESC
			LIMIT ?
		)
		SELECT
			c.id AS chunk_id,
			c.document_id,
			d.title AS document_title,
			c.chunk_index,
			c.section_title,
			c.content,
			COALESCE(v.v_rank, 0) AS vector_rank,
			COALESCE(f.f_rank, 0) AS fulltext_rank,
			COALESCE(v.cosine_sim, 0) AS cosine_similarity,
			(
				COALESCE(? / (? + v.v_rank::double precision), 0.0) +
				COALESCE(? / (? + f.f_rank::double precision), 0.0)
			) AS rrf_score
		FROM vector_search v
		FULL OUTER JOIN fts_search f ON v.chunk_id = f.chunk_id
		JOIN document_chunks c ON c.id = COALESCE(v.chunk_id, f.chunk_id)
		JOIN knowledge_documents d ON d.id = c.document_id
		ORDER BY rrf_score DESC, vector_rank ASC, chunk_id ASC
		LIMIT ?
	`

	var rows []hybridSearchRow
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 仅在当前只读查询事务内调高 HNSW 搜索广度，缓解多租户过滤下的召回饥饿
		_ = tx.Exec(`SET LOCAL hnsw.ef_search = 80`).Error
		return tx.Raw(hybridSQL,
			vecLit, vecLit, q.TenantID, vecLit, candidateLimit,
			orTSQuery, q.TenantID, orTSQuery, orTSQuery, orTSQuery, candidateLimit,
			vecWeight, float64(rrfK), ftsWeight, float64(rrfK),
			topK,
		).Scan(&rows).Error
	})
	if err != nil {
		return nil, fmt.Errorf("pgvector hybrid search: %w", mapErr(err))
	}

	hits := make([]domain.HybridSearchHit, 0, len(rows))
	for _, row := range rows {
		hits = append(hits, domain.HybridSearchHit{
			ChunkID:          row.ChunkID,
			DocumentID:       row.DocumentID,
			DocumentTitle:    row.DocumentTitle,
			ChunkIndex:       row.ChunkIndex,
			SectionTitle:     row.SectionTitle,
			Content:          row.Content,
			VectorRank:       row.VectorRank,
			FullTextRank:     row.FullTextRank,
			CosineSimilarity: row.CosineSimilarity,
			RRFScore:         row.RRFScore,
		})
	}
	return hits, nil
}

func formatVectorLiteral(vec []float32) string {
	var b strings.Builder
	b.Grow(len(vec)*10 + 2)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// buildSafeORTSQuery 将预处理后的分词串构造为安全的 PostgreSQL OR tsquery（如 "err_pgv_4092 | pgv | 4092 | 修复"）。
// 生产避坑：严禁对自然语言提问（如 "ERR_PGV_4092 怎么修复"）直接用 plainto_tsquery()——
// 因为 plainto_tsquery 会把所有词用严格 AND (&) 拼接，只要原文里没出现口语词“怎么”，整条全文检索就会返回 0 命中！
// 通过严格字符清洗构造 OR 查询并结合 ts_rank_cd 词频/覆盖率排序，既保证零语法注入风险，又确保精准命中率最高。
func buildSafeORTSQuery(searchText string) string {
	fields := strings.Fields(searchText)
	if len(fields) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(fields))
	var cleaned []string
	for _, f := range fields {
		var sb strings.Builder
		for _, r := range f {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r >= 0x4E00 {
				sb.WriteRune(r)
			}
		}
		tok := strings.Trim(sb.String(), "_")
		if tok == "" {
			continue
		}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		cleaned = append(cleaned, tok)
		if len(cleaned) >= 24 {
			break
		}
	}
	return strings.Join(cleaned, " | ")
}
