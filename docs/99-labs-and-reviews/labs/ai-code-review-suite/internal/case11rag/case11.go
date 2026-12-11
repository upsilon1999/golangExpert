package case11rag

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// BuggyChunkText 还原 AI 按 Go 字节下标切片中文的典型灾难：
// 中文在 UTF-8 中占 3 字节，按固定字节长度切分会直接把汉字腰斩为非法 UTF-8 乱码，入库 PostgreSQL 直接报错！
func BuggyChunkText(text string, chunkBytes int) []string {
	var chunks []string
	for start := 0; start < len(text); start += chunkBytes {
		end := min(start+chunkBytes, len(text))
		// ❌ 坑 1：按 byte 切中文，切点大概率落在 3 字节汉字中间，产出非法 UTF-8！
		chunks = append(chunks, text[start:end])
	}
	return chunks
}

// FixedChunkText 生产级修复：
// 全程转为 []rune 按字符数切分，保留 overlap 重叠窗口防语义截断，并前置注入文档标题上下文。
func FixedChunkText(title, text string, chunkRunes, overlap int) []string {
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	if chunkRunes <= 0 {
		chunkRunes = 200
	}
	if overlap >= chunkRunes {
		overlap = chunkRunes / 4
	}
	step := chunkRunes - overlap
	var chunks []string
	for start := 0; start < len(runes); start += step {
		end := min(start+chunkRunes, len(runes))
		body := string(runes[start:end])
		chunks = append(chunks, "["+title+"] "+body)
		if end == len(runes) {
			break
		}
	}
	return chunks
}

// CheckHNSWAlignment 模拟代码审计器核查 pgvector HNSW 索引操作符类与查询距离符号是否一致。
// 余弦距离 <=> 必须配 vector_cosine_ops；L2 距离 <-> 必须配 vector_l2_ops。
func CheckHNSWAlignment(indexOpClass, queryOperator string) bool {
	pairs := map[string]string{
		"vector_cosine_ops": "<=>",
		"vector_l2_ops":     "<->",
		"vector_ip_ops":     "<#>",
	}
	return pairs[indexOpClass] == queryOperator
}

type DocChunk struct {
	ID       string
	TenantID string
	Content  string
	VecRank  int // 越小越相关
	FtsRank  int
}

// BuggyHybridSearchRRF 还原多租户 RRF 混合检索最危险的数据泄露坑：
// 向量路过滤了 tenantID，但全文检索（FTS）CTE 忘了加 WHERE tenant_id = $1，导致把别家公司的机密文档混进召回结果！
func BuggyHybridSearchRRF(corpus []DocChunk, tenantID string) []DocChunk {
	const k = 60.0
	scores := make(map[string]float64)
	byID := make(map[string]DocChunk)

	// 向量 CTE：有 tenant_id 过滤
	for _, d := range corpus {
		if d.TenantID != tenantID {
			continue
		}
		scores[d.ID] += 1.0 / (k + float64(d.VecRank))
		byID[d.ID] = d
	}
	// ❌ 坑 2：全文 CTE 漏了 WHERE tenant_id = $1，把 tenant-B 的高分文档直接融进了 RRF 榜单！
	for _, d := range corpus {
		scores[d.ID] += 1.0 / (k + float64(d.FtsRank))
		byID[d.ID] = d
	}

	return sortByRRF(byID, scores)
}

// FixedHybridSearchRRF 生产级修复：向量与全文两路 CTE 必须同时强制绑定 WHERE tenant_id = $1！
func FixedHybridSearchRRF(corpus []DocChunk, tenantID string) []DocChunk {
	const k = 60.0
	scores := make(map[string]float64)
	byID := make(map[string]DocChunk)

	for _, d := range corpus {
		if d.TenantID != tenantID {
			continue // ✅ 向量路锁定租户
		}
		scores[d.ID] += 1.0 / (k + float64(d.VecRank))
		byID[d.ID] = d
	}
	for _, d := range corpus {
		if d.TenantID != tenantID {
			continue // ✅ 全文路同样锁定租户，彻底杜绝跨租户越权召回
		}
		scores[d.ID] += 1.0 / (k + float64(d.FtsRank))
		byID[d.ID] = d
	}
	return sortByRRF(byID, scores)
}

func sortByRRF(byID map[string]DocChunk, scores map[string]float64) []DocChunk {
	out := make([]DocChunk, 0, len(byID))
	for _, d := range byID {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return scores[out[i].ID] > scores[out[j].ID]
	})
	return out
}

type Summary struct {
	BuggyInvalidUTF8Chunks int
	FixedInvalidUTF8Chunks int
	BuggyHNSWAligned       bool
	FixedHNSWAligned       bool
	BuggyCrossTenantLeaks  int
	FixedCrossTenantLeaks  int
}

func RunDemo() Summary {
	cn := "企业级混合检索架构核心在于多租户隔离与中文语义切分完整性。"
	buggyChunks := BuggyChunkText(cn, 10) // 10 字节不是 3 的倍数，必切出破损汉字！
	buggyBad := 0
	for _, c := range buggyChunks {
		if !utf8.ValidString(c) {
			buggyBad++
		}
	}

	fixedChunks := FixedChunkText("架构规范", cn, 12, 3)
	fixedBad := 0
	for _, c := range fixedChunks {
		if !utf8.ValidString(c) || !strings.HasPrefix(c, "[架构规范] ") {
			fixedBad++
		}
	}

	corpus := []DocChunk{
		{ID: "doc-A1", TenantID: "tenant-A", Content: "A公司报销制度", VecRank: 1, FtsRank: 2},
		{ID: "doc-B1", TenantID: "tenant-B", Content: "B公司机密薪资表", VecRank: 10, FtsRank: 1},
	}
	buggySearch := BuggyHybridSearchRRF(corpus, "tenant-A")
	fixedSearch := FixedHybridSearchRRF(corpus, "tenant-A")

	buggyLeaks := 0
	for _, d := range buggySearch {
		if d.TenantID != "tenant-A" {
			buggyLeaks++
		}
	}
	fixedLeaks := 0
	for _, d := range fixedSearch {
		if d.TenantID != "tenant-A" {
			fixedLeaks++
		}
	}

	return Summary{
		BuggyInvalidUTF8Chunks: buggyBad,
		FixedInvalidUTF8Chunks: fixedBad,
		BuggyHNSWAligned:       CheckHNSWAlignment("vector_l2_ops", "<=>"),
		FixedHNSWAligned:       CheckHNSWAlignment("vector_cosine_ops", "<=>"),
		BuggyCrossTenantLeaks:  buggyLeaks,
		FixedCrossTenantLeaks:  fixedLeaks,
	}
}
