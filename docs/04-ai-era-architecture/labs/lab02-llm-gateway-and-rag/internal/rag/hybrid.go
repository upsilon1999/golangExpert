package rag

import (
	"context"
	"sort"
	"strings"
	"unicode"
)

// IndexedChunk 是已入库的知识片段（同时包含向量与全文索引词表）。
type IndexedChunk struct {
	ID          string
	TenantID    string
	DocTitle    string
	Content     string
	SearchText  string    // 经过中英文统一分词预处理后的文本（兼容 PG 'simple' 分词器）
	Embedding   []float32 // 语义向量
	TokenFreq   map[string]int
}

// SearchHit 表示一次检索命中的详细打分拆解，方便直观对照“纯向量 vs 纯全文 vs RRF 混合”。
type SearchHit struct {
	ID           string
	DocTitle     string
	Content      string
	VectorRank   int     // 0 表示未进入向量 TopK 候选集
	FTSRank      int     // 0 表示未进入关键词全文 TopK 候选集
	VectorSim    float64 // 余弦相似度
	FTSScore     float64 // 关键词匹配分
	RRFScore     float64 // 最终倒数排名融合分
}

// BuildSearchableText 将中英文混合文本预处理为对 PostgreSQL 'simple' 全文索引友好的词元串：
// - 英文单词、错误码（如 ERR_PGV_4092）、型号（如 Aether-X900）完整保留为小写词元；
// - 连续中文字符拆分为 2-gram（双字滑动窗口，如“断连止损” -> “断连 连止 止损”），
//   使得即使在未安装 zhparser 插件的标准 pgvector/pg16 官方镜像中，中文全文检索也能精准生效！
func BuildSearchableText(text string) string {
	tokens := TokenizeMixed(text)
	return strings.Join(tokens, " ")
}

// TokenizeMixed 提取英文标识符/数字词元 + 中文 2-gram 词元。
func TokenizeMixed(text string) []string {
	lower := strings.ToLower(text)
	var tokens []string
	var asciiBuf strings.Builder
	var cjkBuf []rune

	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			tok := strings.Trim(asciiBuf.String(), "-_.")
			if tok != "" {
				tokens = append(tokens, tok)
			}
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		if len(cjkBuf) == 1 {
			tokens = append(tokens, string(cjkBuf[0]))
		} else if len(cjkBuf) >= 2 {
			for i := 0; i < len(cjkBuf)-1; i++ {
				tokens = append(tokens, string(cjkBuf[i:i+2]))
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range lower {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.':
			flushCJK()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

// ComputeRRF 计算单条文档的 Reciprocal Rank Fusion（倒数排名融合）总分。
// 公式：RRF(d) = w_vec / (k + rank_vec) + w_fts / (k + rank_fts)
// 其中 k 通常取 60，rank 从 1 开始计数；若某一路未命中（rank <= 0），该路贡献为 0。
func ComputeRRF(vecRank, ftsRank int, k float64, wVec, wFTS float64) float64 {
	if k <= 0 {
		k = 60.0
	}
	var score float64
	if vecRank > 0 {
		score += wVec / (k + float64(vecRank))
	}
	if ftsRank > 0 {
		score += wFTS / (k + float64(ftsRank))
	}
	return score
}

// MemoryHybridStore 零外部依赖的内存混合检索引擎，算法逻辑与 pgvector SQL 100% 对齐。
type MemoryHybridStore struct {
	embedder Embedder
	chunks   []IndexedChunk
}

func NewMemoryHybridStore(embedder Embedder) *MemoryHybridStore {
	return &MemoryHybridStore{embedder: embedder}
}

func (s *MemoryHybridStore) Add(ctx context.Context, id, tenantID, docTitle, content string) error {
	vec, err := s.embedder.Embed(ctx, content)
	if err != nil {
		return err
	}
	toks := TokenizeMixed(content)
	freq := make(map[string]int, len(toks))
	for _, t := range toks {
		freq[t]++
	}
	s.chunks = append(s.chunks, IndexedChunk{
		ID:         id,
		TenantID:   tenantID,
		DocTitle:   docTitle,
		Content:    content,
		SearchText: strings.Join(toks, " "),
		Embedding:  vec,
		TokenFreq:  freq,
	})
	return nil
}

// SearchVector 仅使用向量余弦相似度召回 TopK（受 tenantID 强隔离，且通过 minSim 过滤低相关噪声）。
// 生产经验：如果不过滤低相似度文档（例如 sim < 0.25），无关文档在 RRF 中会因为蹭到“向量排第 2 + 命中单个停用词”而被错误顶到榜首！
func (s *MemoryHybridStore) SearchVector(ctx context.Context, tenantID, query string, topK int) ([]SearchHit, error) {
	return s.SearchVectorWithMinSim(ctx, tenantID, query, topK, 0.25)
}

// SearchVectorWithMinSim 支持自定义最低余弦相似度阈值的向量召回。
func (s *MemoryHybridStore) SearchVectorWithMinSim(ctx context.Context, tenantID, query string, topK int, minSim float64) ([]SearchHit, error) {
	qVec, err := s.embedder.Embed(ctx, query)
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, c := range s.chunks {
		if c.TenantID != tenantID {
			continue
		}
		sim := CosineSimilarity(qVec, c.Embedding)
		if sim < minSim {
			continue
		}
		hits = append(hits, SearchHit{
			ID:        c.ID,
			DocTitle:  c.DocTitle,
			Content:   c.Content,
			VectorSim: sim,
		})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].VectorSim == hits[j].VectorSim {
			return hits[i].ID < hits[j].ID
		}
		return hits[i].VectorSim > hits[j].VectorSim
	})
	if topK > 0 && len(hits) > topK {
		hits = hits[:topK]
	}
	for i := range hits {
		hits[i].VectorRank = i + 1
	}
	return hits, nil
}

// SearchKeyword 仅使用关键词全文匹配（精确词项权重更高，模拟 BM25/ts_rank）召回 TopK。
func (s *MemoryHybridStore) SearchKeyword(tenantID, query string, topK int) []SearchHit {
	qToks := TokenizeMixed(query)
	if len(qToks) == 0 {
		return nil
	}
	// 去重查询词，并计算简化逆文档频率（IDF 越大说明词越稀有，例如错误码 ERR_PGV_4092）。
	uniqueQ := make(map[string]struct{}, len(qToks))
	for _, t := range qToks {
		uniqueQ[t] = struct{}{}
	}
	docFreq := make(map[string]int, len(uniqueQ))
	totalDocs := 0
	for _, c := range s.chunks {
		if c.TenantID != tenantID {
			continue
		}
		totalDocs++
		for qt := range uniqueQ {
			if c.TokenFreq[qt] > 0 {
				docFreq[qt]++
			}
		}
	}

	var hits []SearchHit
	for _, c := range s.chunks {
		if c.TenantID != tenantID {
			continue
		}
		var score float64
		for qt := range uniqueQ {
			tf := c.TokenFreq[qt]
			if tf == 0 {
				continue
			}
			// 稀有词（如精确错误码/专有名词）获得更高权重，贴近真实 BM25 行为。
			idf := float64(totalDocs+1) / float64(docFreq[qt]+1)
			score += float64(tf) * idf
		}
		if score > 0 {
			hits = append(hits, SearchHit{
				ID:       c.ID,
				DocTitle: c.DocTitle,
				Content:  c.Content,
				FTSScore: score,
			})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].FTSScore == hits[j].FTSScore {
			return hits[i].ID < hits[j].ID
		}
		return hits[i].FTSScore > hits[j].FTSScore
	})
	if topK > 0 && len(hits) > topK {
		hits = hits[:topK]
	}
	for i := range hits {
		hits[i].FTSRank = i + 1
	}
	return hits
}

// SearchHybridRRF 执行双路召回并用 RRF 公式融合排名。
func (s *MemoryHybridStore) SearchHybridRRF(ctx context.Context, tenantID, query string, candidateK, finalTopK int, rrfK float64) ([]SearchHit, error) {
	if candidateK <= 0 {
		candidateK = 20
	}
	if finalTopK <= 0 {
		finalTopK = 5
	}
	if rrfK <= 0 {
		rrfK = 60.0
	}

	vecHits, err := s.SearchVector(ctx, tenantID, query, candidateK)
	if err != nil {
		return nil, err
	}
	ftsHits := s.SearchKeyword(tenantID, query, candidateK)

	merged := make(map[string]*SearchHit)
	for _, h := range vecHits {
		cp := h
		merged[h.ID] = &cp
	}
	for _, h := range ftsHits {
		if existing, ok := merged[h.ID]; ok {
			existing.FTSRank = h.FTSRank
			existing.FTSScore = h.FTSScore
		} else {
			cp := h
			merged[h.ID] = &cp
		}
	}

	results := make([]SearchHit, 0, len(merged))
	for _, h := range merged {
		h.RRFScore = ComputeRRF(h.VectorRank, h.FTSRank, rrfK, 1.0, 1.0)
		results = append(results, *h)
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].RRFScore == results[j].RRFScore {
			if results[i].VectorSim == results[j].VectorSim {
				return results[i].ID < results[j].ID
			}
			return results[i].VectorSim > results[j].VectorSim
		}
		return results[i].RRFScore > results[j].RRFScore
	})
	if len(results) > finalTopK {
		results = results[:finalTopK]
	}
	return results, nil
}
