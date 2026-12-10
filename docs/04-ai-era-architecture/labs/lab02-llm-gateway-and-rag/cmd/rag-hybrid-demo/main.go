package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/golangExpert/lab02-llm-gateway-and-rag/internal/rag"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	usePG := flag.Bool("pg", false, "连接本机 Docker PostgreSQL (pgvector) 执行真实 HNSW + GIN RRF SQL 检索")
	flag.Parse()

	fmt.Println("=========================================================================")
	fmt.Println(" Mini-Lab 2B — UTF-8 安全切片、余弦相似度与 RRF 混合检索（纯向量 vs 全文 vs RRF）")
	fmt.Println("=========================================================================")

	// -------------------------------------------------------------------------
	// 实验 1：亲眼见证按 byte 切片腰斩中文产生乱码 vs 按 []rune 安全切片
	// -------------------------------------------------------------------------
	fmt.Println("\n[实验 1] 按字节切片破坏 UTF-8 中文 vs 生产级 []rune Markdown 切片")
	sampleCN := "企业级RAG严禁按字节切片，中文占3字节！"
	bad := rag.NaiveByteChunk(sampleCN, 10)
	badCorrupted := false
	for _, s := range bad {
		if rag.HasInvalidUTF8(s) {
			badCorrupted = true
			break
		}
	}
	fmt.Printf("  ❌ NaiveByteChunk(10 bytes): %q (包含损坏 UTF-8? %v)\n", bad, badCorrupted)

	mdDoc := `## SSE 背压与流式代理
当上游大模型生成速度快于慢速移动端客户端消费速度时，Go 服务端依赖 TCP 发送缓冲区形成自然背压。

## 常见错误码
错误码 ERR_PGV_4092（适用固件 Aether-X900）：表示 HNSW 索引操作符类写成了 vector_l2_ops，需改为 vector_cosine_ops。`

	goodChunks := rag.SplitMarkdown("doc-ops", "AetherGate 运维手册", mdDoc, rag.ChunkerConfig{ChunkSize: 60, Overlap: 12})
	for _, c := range goodChunks {
		fmt.Printf("  ✅ Chunk #%d (Section=%q, Runes=%d, 乱码=%v): %q\n",
			c.ChunkIndex, c.Section, c.RuneCount, rag.HasInvalidUTF8(c.Content), c.Content)
	}

	// -------------------------------------------------------------------------
	// 实验 2：构建知识库，用 3 类典型查询横向对比 纯向量 / 纯关键词 / RRF 混合召回
	// -------------------------------------------------------------------------
	ctx := context.Background()
	embedder := rag.NewDemoSemanticEmbedder()
	memStore := rag.NewMemoryHybridStore(embedder)

	docs := []struct {
		ID    string
		Title string
		Text  string
	}{
		{
			ID:    "chunk-sse-cancel",
			Title: "LLM 网关流式手册",
			Text:  "在 Go LLM Gateway 中，必须将客户端 r.Context() 传递给上游 HTTP 请求。用户中途关闭浏览器时，上游推理立即取消以止损 Token 费用。",
		},
		{
			ID:    "chunk-err-4092",
			Title: "数据库故障错误码字典",
			Text:  "错误码 ERR_PGV_4092（适用型号 Aether-X900）：表示 HNSW 索引操作符类与 <=> 运算符不匹配，请重建为 vector_cosine_ops。",
		},
		{
			ID:    "chunk-tpm-lua",
			Title: "限流与计费规范",
			Text:  "高并发 AI 网关通过 Redis Lua 原子脚本实现 RPM 与 TPM 双维度预扣（Reserve）与流后回补（Reconcile）。",
		},
		{
			ID:    "chunk-rag-rrf",
			Title: "企业级 RAG 混合检索指南",
			Text:  "结合 PostgreSQL pgvector HNSW 向量检索与 tsvector 全文检索，利用 RRF 倒数排名融合公式，同时解决专有名词召回差与同义语义漏召回问题。",
		},
	}

	for _, d := range docs {
		_ = memStore.Add(ctx, d.ID, "tenant-demo", d.Title, d.Text)
	}

	queries := []struct {
		Label string
		Query string
	}{
		{"查询 A（生僻精确错误码 -> 暴露纯向量盲区）", "ERR_PGV_4092 怎么修复"},
		{"查询 B（口语同义表达 -> 暴露纯关键词盲区）", "前端页面断开后怎么避免白烧钱"},
		{"查询 C（语义 + 专有词混合 -> 见证双路共振登顶）", "pgvector HNSW 混合检索 RRF 原理"},
	}

	fmt.Println("\n[实验 2] 三路检索效果横向对比（内存引擎，算法与 pgvector SQL 100% 等价）")
	for _, q := range queries {
		fmt.Printf("\n>>> %s\n    Query: %q\n", q.Label, q.Query)

		vecHits, _ := memStore.SearchVector(ctx, "tenant-demo", q.Query, 3)
		ftsHits := memStore.SearchKeyword("tenant-demo", q.Query, 3)
		rrfHits, _ := memStore.SearchHybridRRF(ctx, "tenant-demo", q.Query, 10, 3, 60)

		fmt.Printf("    [纯向量 Top1]   %-18s (CosineSim=%.4f)\n", topID(vecHits), topSim(vecHits))
		fmt.Printf("    [纯全文 Top1]   %-18s (FTSScore=%.2f)\n", topID(ftsHits), topFTS(ftsHits))
		fmt.Println("    [RRF 混合 Top3]")
		for i, h := range rrfHits {
			fmt.Printf("      #%d %-18s | RRF=%.5f (VecRank=%d, FTSRank=%d, CosSim=%.3f)\n",
				i+1, h.ID, h.RRFScore, h.VectorRank, h.FTSRank, h.VectorSim)
		}
	}

	// -------------------------------------------------------------------------
	// 可选实验 3：连接本机 Docker pgvector/pgvector:pg16 执行真实 SQL 混合召回
	// -------------------------------------------------------------------------
	if *usePG {
		fmt.Println("\n[实验 3] 连接本机 PostgreSQL 16 (pgvector) 执行真实 HNSW + GIN + RRF 单 SQL CTE 查询")
		dsn := os.Getenv("PG_DSN")
		if dsn == "" {
			dsn = "postgres://postgres:postgres@localhost:5432/aethergate?sslmode=disable"
		}
		pgCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		pool, err := pgxpool.New(pgCtx, dsn)
		if err != nil {
			fmt.Printf("  ❌ 无法创建连接池: %v\n", err)
			os.Exit(1)
		}
		defer pool.Close()

		store := rag.NewPGVectorStore(pool, embedder)
		if err := store.InitSchema(pgCtx); err != nil {
			fmt.Printf("  ❌ 初始化 pgvector 表与 HNSW 索引失败: %v\n", err)
			os.Exit(1)
		}
		_ = store.TruncateTenant(pgCtx, "tenant-demo")
		for _, d := range docs {
			if err := store.UpsertChunk(pgCtx, d.ID, "tenant-demo", d.Title, d.Text); err != nil {
				fmt.Printf("  ❌ 写入切片 %s 失败: %v\n", d.ID, err)
				os.Exit(1)
			}
		}

		for _, q := range queries {
			hits, err := store.HybridSearchRRF(pgCtx, "tenant-demo", q.Query, 10, 3, 60)
			if err != nil {
				fmt.Printf("  ❌ PG RRF 查询失败: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("  PG RRF Query=%q -> Top1=%s (RRF=%.5f, VecRank=%d, FTSRank=%d)\n",
				q.Query, hits[0].ID, hits[0].RRFScore, hits[0].VectorRank, hits[0].FTSRank)
		}
	}
}

func topID(hits []rag.SearchHit) string {
	if len(hits) == 0 {
		return "(无命中!)"
	}
	return hits[0].ID
}

func topSim(hits []rag.SearchHit) float64 {
	if len(hits) == 0 {
		return 0
	}
	return hits[0].VectorSim
}

func topFTS(hits []rag.SearchHit) float64 {
	if len(hits) == 0 {
		return 0
	}
	return hits[0].FTSScore
}
