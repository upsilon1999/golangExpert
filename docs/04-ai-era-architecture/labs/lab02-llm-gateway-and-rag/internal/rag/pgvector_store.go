package rag

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGVectorStore 是运行在 PostgreSQL 16 + pgvector 上的生产级混合检索引擎。
// 对应 infra/docker-compose.yml 中的 pgvector/pgvector:pg16 与 aethergate 数据库。
type PGVectorStore struct {
	pool     *pgxpool.Pool
	embedder Embedder
}

func NewPGVectorStore(pool *pgxpool.Pool, embedder Embedder) *PGVectorStore {
	return &PGVectorStore{pool: pool, embedder: embedder}
}

// InitSchema 创建实验表、HNSW 向量索引（vector_cosine_ops）与 GIN 全文倒排索引。
func (s *PGVectorStore) InitSchema(ctx context.Context) error {
	ddl := fmt.Sprintf(`
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS lab02_rag_chunks (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL,
    doc_title   TEXT NOT NULL,
    content     TEXT NOT NULL,
    search_text TEXT NOT NULL,
    embedding   vector(%d) NOT NULL,
    -- 生成列自动维护 tsvector：写入 search_text 时由 PG 自动建倒排词元，零人工同步负担！
    tsv         tsvector GENERATED ALWAYS AS (to_tsvector('simple', search_text)) STORED
);

-- 租户过滤常规索引
CREATE INDEX IF NOT EXISTS idx_lab02_rag_chunks_tenant
    ON lab02_rag_chunks (tenant_id);

-- 关键细节：operator class 必须用 vector_cosine_ops，才能被 <=> 余弦距离查询命中！
CREATE INDEX IF NOT EXISTS idx_lab02_rag_chunks_embedding_hnsw
    ON lab02_rag_chunks USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- GIN 倒排索引支撑毫秒级全文关键词检索
CREATE INDEX IF NOT EXISTS idx_lab02_rag_chunks_tsv_gin
    ON lab02_rag_chunks USING gin (tsv);
`, s.embedder.Dim())

	_, err := s.pool.Exec(ctx, ddl)
	if err != nil {
		return fmt.Errorf("init pgvector schema: %w", err)
	}
	return nil
}

// TruncateTenant 清空指定租户的实验数据，保证每次运行可重复。
func (s *PGVectorStore) TruncateTenant(ctx context.Context, tenantID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM lab02_rag_chunks WHERE tenant_id = $1`, tenantID)
	return err
}

// UpsertChunk 向量化并幂等写入单条知识切片。
func (s *PGVectorStore) UpsertChunk(ctx context.Context, id, tenantID, docTitle, content string) error {
	vec, err := s.embedder.Embed(ctx, content)
	if err != nil {
		return err
	}
	searchText := BuildSearchableText(content)
	vecLiteral := FormatPGVector(vec)

	const sql = `
INSERT INTO lab02_rag_chunks (id, tenant_id, doc_title, content, search_text, embedding)
VALUES ($1, $2, $3, $4, $5, $6::vector)
ON CONFLICT (id) DO UPDATE SET
    tenant_id   = EXCLUDED.tenant_id,
    doc_title   = EXCLUDED.doc_title,
    content     = EXCLUDED.content,
    search_text = EXCLUDED.search_text,
    embedding   = EXCLUDED.embedding
`
	_, err = s.pool.Exec(ctx, sql, id, tenantID, docTitle, content, searchText, vecLiteral)
	return err
}

// HybridSearchRRF 在单个 PostgreSQL 事务中执行“向量 HNSW 召回 + GIN 全文召回 + RRF 融合排序”！
// 重点亮点：
// 1. 使用事务内 SET LOCAL hnsw.ef_search = 100 提升高过滤场景召回率；
// 2. 用单个 CTE SQL 完成两路召回与 FULL OUTER JOIN RRF 融合，减少网络往返且保证快照一致性；
// 3. 查询词同样经过 TokenizeMixed 构造 OR 语义的 tsquery，兼容中英文混合与精确错误码！
func (s *PGVectorStore) HybridSearchRRF(ctx context.Context, tenantID, query string, candidateK, finalTopK int, rrfK float64) ([]SearchHit, error) {
	if candidateK <= 0 {
		candidateK = 20
	}
	if finalTopK <= 0 {
		finalTopK = 5
	}
	if rrfK <= 0 {
		rrfK = 60.0
	}

	qVec, err := s.embedder.Embed(ctx, query)
	if err != nil {
		return nil, err
	}
	vecLiteral := FormatPGVector(qVec)

	// 将分词结果用 |（OR）连接构成安全 tsquery（如 'err_pgv_4092' | '报错' | '排查'），
	// 避免 plainto_tsquery 默认用 &（AND）导致多词查询一字不差才命中。
	toks := TokenizeMixed(query)
	ftsQuery := buildSafeORQuery(toks)

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin readonly tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 在当前只读事务内微调 HNSW 搜索宽度（不影响连接池其他请求）。
	if _, err := tx.Exec(ctx, `SET LOCAL hnsw.ef_search = 100`); err != nil {
		return nil, fmt.Errorf("set hnsw.ef_search: %w", err)
	}

	const hybridSQL = `
WITH vector_candidates AS (
    SELECT
        id,
        doc_title,
        content,
        (1.0 - (embedding <=> $2::vector)) AS vec_sim,
        ROW_NUMBER() OVER (ORDER BY embedding <=> $2::vector ASC, id ASC) AS vec_rank
    FROM lab02_rag_chunks
    WHERE tenant_id = $1
      AND (1.0 - (embedding <=> $2::vector)) >= 0.25
    ORDER BY embedding <=> $2::vector ASC, id ASC
    LIMIT $4
),
fts_candidates AS (
    SELECT
        id,
        doc_title,
        content,
        ts_rank_cd(tsv, to_tsquery('simple', $3)) AS fts_score,
        ROW_NUMBER() OVER (ORDER BY ts_rank_cd(tsv, to_tsquery('simple', $3)) DESC, id ASC) AS fts_rank
    FROM lab02_rag_chunks
    WHERE tenant_id = $1
      AND $3 <> ''
      AND tsv @@ to_tsquery('simple', $3)
    ORDER BY fts_score DESC, id ASC
    LIMIT $4
)
SELECT
    COALESCE(v.id, f.id) AS id,
    COALESCE(v.doc_title, f.doc_title) AS doc_title,
    COALESCE(v.content, f.content) AS content,
    COALESCE(v.vec_rank, 0) AS vec_rank,
    COALESCE(f.fts_rank, 0) AS fts_rank,
    COALESCE(v.vec_sim, 0.0) AS vec_sim,
    COALESCE(f.fts_score, 0.0) AS fts_score,
    (
        COALESCE(1.0 / ($5 + v.vec_rank), 0.0) +
        COALESCE(1.0 / ($5 + f.fts_rank), 0.0)
    ) AS rrf_score
FROM vector_candidates v
FULL OUTER JOIN fts_candidates f ON v.id = f.id
ORDER BY rrf_score DESC, vec_sim DESC, id ASC
LIMIT $6;
`

	rows, err := tx.Query(ctx, hybridSQL, tenantID, vecLiteral, ftsQuery, candidateK, rrfK, finalTopK)
	if err != nil {
		return nil, fmt.Errorf("execute hybrid rrf query: %w", err)
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(
			&h.ID, &h.DocTitle, &h.Content,
			&h.VectorRank, &h.FTSRank,
			&h.VectorSim, &h.FTSScore, &h.RRFScore,
		); err != nil {
			return nil, fmt.Errorf("scan hybrid hit: %w", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return hits, nil
}

// buildSafeORQuery 过滤特殊操作符并将词元转义为 PostgreSQL to_tsquery 的安全字面量。
func buildSafeORQuery(tokens []string) string {
	seen := make(map[string]struct{}, len(tokens))
	var parts []string
	for _, t := range tokens {
		clean := strings.Map(func(r rune) rune {
			if r == '\'' || r == '\\' || r == '&' || r == '|' || r == '!' || r == '(' || r == ')' || r == ':' || r == '*' {
				return -1
			}
			return r
		}, t)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		parts = append(parts, "'"+clean+"'")
	}
	return strings.Join(parts, " | ")
}
