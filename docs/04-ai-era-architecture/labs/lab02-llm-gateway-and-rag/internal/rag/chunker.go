package rag

import (
	"strings"
	"unicode/utf8"
)

// Chunk 表示切分后的单个知识库片段，携带溯源元数据（用于引用标注与多租户隔离）。
type Chunk struct {
	DocID      string
	DocTitle   string
	Section    string
	ChunkIndex int
	Content    string
	RuneCount  int
}

// ChunkerConfig 控制递归字符切片参数（单位一律是 rune 字符数，严禁按 byte 切分！）。
type ChunkerConfig struct {
	ChunkSize int // 单块目标最大字符数（如 300~500 汉字/字符）
	Overlap   int // 相邻两块重叠字符数（通常为 ChunkSize 的 10%~20%，防止关键事实被一刀切两半）
}

// NaiveByteChunk 是一个【反面教材】演示函数：按字节切片会导致多字节 UTF-8 中文被腰斩产生乱码！
func NaiveByteChunk(text string, maxBytes int) []string {
	if maxBytes <= 0 || len(text) == 0 {
		return nil
	}
	var out []string
	for start := 0; start < len(text); start += maxBytes {
		end := start + maxBytes
		if end > len(text) {
			end = len(text)
		}
		out = append(out, text[start:end])
	}
	return out
}

// HasInvalidUTF8 用于检验切片结果是否出现了被截断的损坏 UTF-8 字节。
func HasInvalidUTF8(s string) bool {
	return !utf8.ValidString(s)
}

// SplitMarkdown 生产级 UTF-8 安全切片器：
// 1. 先按 Markdown 二级/三级标题切分，保留每个 Chunk 所属的 Section 上下文；
// 2. 在章节内优先按自然段落（\n\n）与中文句号（。）聚合，尽量不拦腰截断完整句子；
// 3. 超过 ChunkSize 时按 []rune 滑动窗口切片并保留 Overlap 重叠上下文。
func SplitMarkdown(docID, docTitle, markdown string, cfg ChunkerConfig) []Chunk {
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 300
	}
	if cfg.Overlap < 0 {
		cfg.Overlap = 0
	}
	if cfg.Overlap >= cfg.ChunkSize {
		cfg.Overlap = cfg.ChunkSize / 5
	}

	sections := extractSections(markdown)
	var chunks []Chunk
	idx := 0

	for _, sec := range sections {
		pieces := splitSectionWithOverlap(sec.body, cfg.ChunkSize, cfg.Overlap)
		for _, p := range pieces {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			// 上下文增强（Contextual Chunking）：把标题拼进检索内容头部，防止孤立段落丢失主语！
			enriched := trimmed
			if sec.heading != "" {
				enriched = "[" + docTitle + " / " + sec.heading + "]\n" + trimmed
			}
			chunks = append(chunks, Chunk{
				DocID:      docID,
				DocTitle:   docTitle,
				Section:    sec.heading,
				ChunkIndex: idx,
				Content:    enriched,
				RuneCount:  utf8.RuneCountInString(enriched),
			})
			idx++
		}
	}
	return chunks
}

type mdSection struct {
	heading string
	body    string
}

func extractSections(md string) []mdSection {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var sections []mdSection
	curHeading := "概览"
	var curBody strings.Builder

	flush := func() {
		body := strings.TrimSpace(curBody.String())
		if body != "" {
			sections = append(sections, mdSection{heading: curHeading, body: body})
		}
		curBody.Reset()
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			flush()
			curHeading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			continue
		}
		curBody.WriteString(line)
		curBody.WriteByte('\n')
	}
	flush()
	return sections
}

func splitSectionWithOverlap(text string, chunkSize, overlap int) []string {
	paragraphs := strings.Split(text, "\n\n")
	var result []string
	var current strings.Builder
	curRunes := 0

	flushCurrent := func(carryOverlap bool) {
		if current.Len() == 0 {
			return
		}
		finished := current.String()
		result = append(result, finished)
		current.Reset()
		if carryOverlap {
			tail := lastNRunes(finished, overlap)
			if tail != "" {
				current.WriteString(tail)
				curRunes = utf8.RuneCountInString(tail)
				return
			}
		}
		curRunes = 0
	}

	for _, p := range paragraphs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		pRunes := utf8.RuneCountInString(p)

		// 单段本身已超长：先刷出前面累积的块，再单独对超长段做一次 []rune 滑动窗口切片（避免双重重叠！）。
		if pRunes > chunkSize {
			flushCurrent(false)
			result = append(result, splitLongParagraphByRunes(p, chunkSize, overlap)...)
			continue
		}

		if curRunes > 0 && curRunes+1+pRunes > chunkSize {
			flushCurrent(true)
		}
		if current.Len() > 0 {
			current.WriteByte('\n')
			curRunes++
		}
		current.WriteString(p)
		curRunes += pRunes
	}
	flushCurrent(false)
	return result
}

func splitLongParagraphByRunes(p string, chunkSize, overlap int) []string {
	runes := []rune(p)
	if len(runes) <= chunkSize {
		return []string{p}
	}
	step := chunkSize - overlap
	if step <= 0 {
		step = 1
	}
	var out []string
	for start := 0; start < len(runes); start += step {
		end := start + chunkSize
		if end > len(runes) {
			end = len(runes)
		}
		out = append(out, string(runes[start:end]))
		if end == len(runes) {
			break
		}
	}
	return out
}

func lastNRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[len(runes)-n:])
}
