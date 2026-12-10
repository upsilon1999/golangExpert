package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrPermanentPayload 表示载荷本身损坏或业务参数非法，重试 100 次也不可能成功，
// Worker 捕获后应直接跳过重试（如 asynq.SkipRetry）进入人工排查/归档。
var ErrPermanentPayload = errors.New("permanent invalid job payload")

// ErrTransientUpstream 表示下游临时抖动（如 Embedding API 429/503 或网络超时），
// Worker 返回此类错误时，任务队列应按指数退避策略自动重试。
var ErrTransientUpstream = errors.New("transient upstream failure")

// RAGIngestPayload 模拟项目三 AetherGate 的“知识库文档异步切片与向量化”任务载荷。
// 作业队列载荷铁律：只传轻量标识与必要元数据，绝不把几十 MB 的原始 PDF 二进制塞进 Redis！
type RAGIngestPayload struct {
	DocID      string `json:"doc_id"`
	TenantID   int64  `json:"tenant_id"`
	Title      string `json:"title"`
	Content    string `json:"content"`      // 本实验为演示切片逻辑传入精简文本；生产应传对象存储 ObjectKey
	ChunkSize  int    `json:"chunk_size"`   // 每个切片最大字符（rune）数
	FailBefore int    `json:"fail_before"`  // 实验故障注入：前 N 次执行故意返回临时错误，验证重试机制
	Poison     bool   `json:"poison"`       // 实验故障注入：模拟不可修复的毒丸任务，验证 SkipRetry
}

// Validate 对任务载荷做前置合法性校验。
func (p RAGIngestPayload) Validate() error {
	if strings.TrimSpace(p.DocID) == "" {
		return fmt.Errorf("%w: doc_id is required", ErrPermanentPayload)
	}
	if p.TenantID <= 0 {
		return fmt.Errorf("%w: tenant_id must be positive", ErrPermanentPayload)
	}
	if p.Poison {
		return fmt.Errorf("%w: simulated corrupted document format", ErrPermanentPayload)
	}
	if strings.TrimSpace(p.Content) == "" {
		return fmt.Errorf("%w: content cannot be empty", ErrPermanentPayload)
	}
	return nil
}

// SplitIntoChunks 按 UTF-8 字符数（rune）而非字节数安全切分中英文混合文档，
// 避免把一个 3 字节汉字从中间劈开导致乱码。
func SplitIntoChunks(text string, maxRunes int) []string {
	if maxRunes <= 0 {
		maxRunes = 40
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if utf8.RuneCountInString(trimmed) <= maxRunes {
		return []string{trimmed}
	}

	runes := []rune(trimmed)
	chunks := make([]string, 0, (len(runes)+maxRunes-1)/maxRunes)
	for start := 0; start < len(runes); start += maxRunes {
		end := start + maxRunes
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, string(runes[start:end]))
	}
	return chunks
}
