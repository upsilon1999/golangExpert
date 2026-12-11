package rag

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChunkMarkdownUTF8SafeHeadingsAndOverlap(t *testing.T) {
	doc := strings.Join([]string{
		"# 第一章 SSE 流式背压原理",
		"在 Go 语言中，每当客户端读取速度慢于上游大模型推理速度时，内核 TCP 发送缓冲区会被迅速写满。此时调用 Flush 会自然阻塞写协程，从而形成零拷贝背压。",
		"必须注意：绝对不能按字节长度截断中文 UTF-8 字符串，否则会出现乱码替换符。同时需要保留足够的重叠窗口，防止关键架构结论恰好落在两段边界上被拦腰斩断！",
		"",
		"## 1.2 错误码排查手册",
		"当数据库报出 ERR_PGV_4092 错误码时，说明 HNSW 索引操作符类与查询运算符不匹配。请立即检查索引是否使用了 vector_cosine_ops。",
	}, "\n")

	chunks := ChunkMarkdown("tenant-demo", "doc-1", "AetherGate 运维手册", doc, ChunkOptions{
		MaxRunes:     90,
		OverlapRunes: 20,
	})
	if len(chunks) < 3 {
		t.Fatalf("expected >= 3 chunks, got %d", len(chunks))
	}

	seenErrCode := false
	for i, c := range chunks {
		if !utf8.ValidString(c.Content) {
			t.Fatalf("chunk %d contains invalid UTF-8 bytes: %q", i, c.Content)
		}
		if !strings.HasPrefix(c.Content, "[文档: AetherGate 运维手册 | 章节: ") {
			t.Fatalf("chunk %d missing contextual header: %q", i, c.Content)
		}
		if c.ChunkIndex != i {
			t.Fatalf("chunk index mismatch: want %d got %d", i, c.ChunkIndex)
		}
		if strings.Contains(c.Content, "ERR_PGV_4092") {
			seenErrCode = true
			if c.SectionTitle != "1.2 错误码排查手册" {
				t.Fatalf("expected section heading '1.2 错误码排查手册', got %q", c.SectionTitle)
			}
		}
		if strings.TrimSpace(c.SearchText) == "" {
			t.Fatalf("chunk %d has empty SearchText", i)
		}
	}
	if !seenErrCode {
		t.Fatalf("expected ERR_PGV_4092 to be preserved in chunks")
	}
}

func TestBuildSearchTextBilingualAndExactErrorCode(t *testing.T) {
	st := BuildSearchText("排查 ERR_PGV_4092 与客户端断连止损 SetWriteDeadline")
	for _, want := range []string{"err_pgv_4092", "pgv", "4092", "setwritedeadline", "断连", "止损"} {
		if !strings.Contains(st, want) {
			t.Fatalf("expected BuildSearchText to contain %q, got %q", want, st)
		}
	}
}

func TestFormatVectorLiteralAndCosineSimilarity(t *testing.T) {
	a := NormalizeVector([]float32{3, 4, 0}, 3)
	b := NormalizeVector([]float32{30, 40, 0}, 3)
	c := NormalizeVector([]float32{0, 0, 5}, 3)

	if sim := CosineSimilarity(a, b); sim < 0.9999 {
		t.Fatalf("expected parallel vectors cosine ~1.0, got %f", sim)
	}
	if sim := CosineSimilarity(a, c); sim > 0.0001 || sim < -0.0001 {
		t.Fatalf("expected orthogonal vectors cosine ~0.0, got %f", sim)
	}
	lit := FormatVectorLiteral([]float32{0.5, -0.25})
	if lit != "[0.500000,-0.250000]" {
		t.Fatalf("unexpected vector literal: %s", lit)
	}
}
