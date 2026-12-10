package rag

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestUnit_RuneSafeChunkerVsByteCorruption(t *testing.T) {
	cnText := "企业级RAG系统严禁按字节切片，因为UTF-8中文字符占3个字节，腰斩就会产生乱码！"

	// 1. 反面教材：按 10 字节硬切必然腰斩中文字符，触发 HasInvalidUTF8 == true！
	badChunks := NaiveByteChunk(cnText, 10)
	foundCorrupted := false
	for _, c := range badChunks {
		if HasInvalidUTF8(c) {
			foundCorrupted = true
			break
		}
	}
	if !foundCorrupted {
		t.Fatalf("expected NaiveByteChunk to corrupt multi-byte UTF-8 Chinese text, got %q", badChunks)
	}

	// 2. 正确做法：SplitMarkdown 全程基于 []rune 切片并保留标题上下文和 Overlap 重叠！
	doc := "## SSE 背压控制\n" +
		"当上游大模型吐字速度快于慢速手机客户端接收速度时，Go 网关通过 TCP 发送缓冲区自然形成背压。\n\n" +
		"严禁在网关内存中无限缓存未发出的 SSE 帧，否则高并发下极易触发进程 OOM 崩溃。\n" +
		"## 断连止损\n" +
		"务必将 r.Context() 传递给上游 HTTP 请求，一旦浏览器关闭连接，立即中止上游推理。"

	goodChunks := SplitMarkdown("doc-01", "AetherGate 运维手册", doc, ChunkerConfig{
		ChunkSize: 45,
		Overlap:   10,
	})
	if len(goodChunks) < 2 {
		t.Fatalf("expected >= 2 chunks, got %d", len(goodChunks))
	}
	for i, c := range goodChunks {
		if HasInvalidUTF8(c.Content) {
			t.Fatalf("chunk %d contains corrupted UTF-8: %q", i, c.Content)
		}
		if !strings.Contains(c.Content, "AetherGate 运维手册") {
			t.Fatalf("chunk %d missing enriched doc title header: %q", i, c.Content)
		}
	}
}

func TestUnit_CosineSimilarityAndDistanceMath(t *testing.T) {
	// 相同方向但长度不同的两个向量：余弦相似度必须为 1.0，余弦距离必须为 0.0！
	v1 := []float32{1, 2, 0}
	v2 := []float32{10, 20, 0}
	if sim := CosineSimilarity(v1, v2); math.Abs(sim-1.0) > 1e-6 {
		t.Fatalf("expected cosine similarity 1.0 for parallel vectors, got %f", sim)
	}
	if dist := CosineDistance(v1, v2); math.Abs(dist) > 1e-6 {
		t.Fatalf("expected cosine distance 0.0, got %f", dist)
	}

	// 正交向量（夹角 90°）：余弦相似度为 0.0，余弦距离为 1.0。
	v3 := []float32{0, 0, 5}
	if sim := CosineSimilarity(v1, v3); math.Abs(sim) > 1e-6 {
		t.Fatalf("expected cosine similarity 0.0 for orthogonal vectors, got %f", sim)
	}
	if dist := CosineDistance(v1, v3); math.Abs(dist-1.0) > 1e-6 {
		t.Fatalf("expected cosine distance 1.0, got %f", dist)
	}

	// 验证 RRF 数学直觉：双路都排第 2 的文档，应稳稳击败单路排第 1 但另一路落榜的文档！
	dualRank2 := ComputeRRF(2, 2, 60, 1.0, 1.0)  // 1/62 + 1/62 = 0.032258
	singleRank1 := ComputeRRF(1, 0, 60, 1.0, 1.0) // 1/61 + 0    = 0.016393
	if dualRank2 <= singleRank1 {
		t.Fatalf("expected dual rank #2 (%f) > single rank #1 (%f)", dualRank2, singleRank1)
	}
}

func sampleKnowledgeBase() []struct {
	ID    string
	Title string
	Text  string
} {
	return []struct {
		ID    string
		Title string
		Text  string
	}{
		{
			ID:    "chunk-sse-cancel",
			Title: "LLM Gateway 流式手册",
			Text:  "在 Go LLM 网关中，必须通过 http.NewRequestWithContext(r.Context(), ...) 透传客户端取消信号。当用户中途关闭页面时，上游推理会立刻中止，防止白烧 Token 账单。",
		},
		{
			ID:    "chunk-err-code",
			Title: "数据库运维错误码字典",
			Text:  "错误码 ERR_PGV_4092（适用型号 Aether-X900）：表示 HNSW 索引操作符类与查询运算符不匹配，请将 vector_l2_ops 重建为 vector_cosine_ops。",
		},
		{
			ID:    "chunk-tpm-lua",
			Title: "限流与计费规范",
			Text:  "高并发 AI 网关需要同时限制 RPM 与 TPM，使用 Redis Lua 脚本执行两阶段预估预扣与流后回补（Reserve + Reconcile），避免并发竞态穿透配额。",
		},
		{
			ID:    "chunk-rag-rrf",
			Title: "RAG 混合检索架构",
			Text:  "企业级 RAG 使用 PostgreSQL pgvector HNSW 向量召回结合 tsvector 全文检索，通过 RRF 倒数排名融合公式兼顾语义理解与专有名词精确匹配。",
		},
	}
}

func TestUnit_HybridRRFBeatsPureVectorAndPureKeyword(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryHybridStore(NewDemoSemanticEmbedder())
	for _, item := range sampleKnowledgeBase() {
		if err := store.Add(ctx, item.ID, "tenant-a", item.Title, item.Text); err != nil {
			t.Fatalf("add chunk %s: %v", item.ID, err)
		}
	}
	// 注入一条其他租户的数据，顺便验证多租户隔离绝不会串数据！
	_ = store.Add(ctx, "chunk-other-tenant", "tenant-b", "机密文档", "错误码 ERR_PGV_4092 属于租户 B 机密")

	// 场景 1：查询精确错误码 "ERR_PGV_4092"
	// 纯向量查询不认识生僻错误码，容易把不相关段落排到前面；RRF 混合检索必须稳稳把 chunk-err-code 排第 1！
	hits1, err := store.SearchHybridRRF(ctx, "tenant-a", "ERR_PGV_4092", 10, 3, 60)
	if err != nil {
		t.Fatalf("hybrid search 1 failed: %v", err)
	}
	if len(hits1) == 0 || hits1[0].ID != "chunk-err-code" {
		t.Fatalf("expected chunk-err-code at #1 for exact error code query, got %+v", hits1)
	}
	for _, h := range hits1 {
		if h.ID == "chunk-other-tenant" {
			t.Fatal("tenant isolation breached! leaked tenant-b chunk to tenant-a")
		}
	}

	// 场景 2：纯语义同义问法（故意避开文档里的字面原词）
	// 关键词路可能零命中或很弱，但向量路稳稳命中 chunk-sse-cancel -> RRF 第 1！
	hits2, err := store.SearchHybridRRF(ctx, "tenant-a", "浏览器突然断开怎么避免浪费钱", 10, 3, 60)
	if err != nil {
		t.Fatalf("hybrid search 2 failed: %v", err)
	}
	if len(hits2) == 0 || hits2[0].ID != "chunk-sse-cancel" {
		t.Fatalf("expected chunk-sse-cancel at #1 for semantic synonym query, got %+v", hits2)
	}

	// 场景 3：语义 + 专有词混合问法 -> 双路同时命中 chunk-rag-rrf，RRF 分数显著领先！
	hits3, err := store.SearchHybridRRF(ctx, "tenant-a", "pgvector 混合检索 RRF 怎么融合排名", 10, 3, 60)
	if err != nil {
		t.Fatalf("hybrid search 3 failed: %v", err)
	}
	if len(hits3) == 0 || hits3[0].ID != "chunk-rag-rrf" {
		t.Fatalf("expected chunk-rag-rrf at #1 for mixed query, got %+v", hits3)
	}
	if hits3[0].VectorRank == 0 || hits3[0].FTSRank == 0 {
		t.Fatalf("expected dual hit (both VectorRank and FTSRank > 0), got %+v", hits3[0])
	}
}

func TestIntegration_PGVectorHNSWAndRRFHybridSearch(t *testing.T) {
	dsn := os.Getenv("PG_DSN")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/aethergate?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		if os.Getenv("REQUIRE_DOCKER") == "1" {
			t.Fatalf("REQUIRE_DOCKER=1 but pgxpool.New failed: %v", err)
		}
		t.Skipf("skipping pgvector integration test: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		if os.Getenv("REQUIRE_DOCKER") == "1" {
			t.Fatalf("REQUIRE_DOCKER=1 but Postgres unreachable: %v", err)
		}
		t.Skipf("skipping pgvector integration test (Postgres not running): %v", err)
	}

	store := NewPGVectorStore(pool, NewDemoSemanticEmbedder())
	if err := store.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema failed: %v", err)
	}
	if err := store.TruncateTenant(ctx, "tenant-pg-test"); err != nil {
		t.Fatalf("TruncateTenant failed: %v", err)
	}

	for _, item := range sampleKnowledgeBase() {
		if err := store.UpsertChunk(ctx, "pg-"+item.ID, "tenant-pg-test", item.Title, item.Text); err != nil {
			t.Fatalf("UpsertChunk %s failed: %v", item.ID, err)
		}
	}

	hits, err := store.HybridSearchRRF(ctx, "tenant-pg-test", "排查 ERR_PGV_4092 索引不匹配", 10, 3, 60)
	if err != nil {
		t.Fatalf("PG HybridSearchRRF failed: %v", err)
	}
	if len(hits) == 0 || hits[0].ID != "pg-chunk-err-code" {
		t.Fatalf("expected pg-chunk-err-code at #1 in PostgreSQL pgvector RRF, got %+v", hits)
	}
}
