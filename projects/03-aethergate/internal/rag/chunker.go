package rag

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/golangExpert/aethergate/internal/domain"
)

// ChunkOptions 控制 Markdown 章节感知切片器的窗口尺寸与重叠长度（单位全部为 UTF-8 Rune 字符数，严禁按字节切！）。
type ChunkOptions struct {
	MaxRunes     int // 单切片正文最大字符数（默认 400）
	OverlapRunes int // 相邻切片重叠字符数（默认 60，防止关键结论正好跨界被切断）
}

// DefaultChunkOptions 返回经过实战调优的默认中英文混合切片参数。
func DefaultChunkOptions() ChunkOptions {
	return ChunkOptions{
		MaxRunes:     400,
		OverlapRunes: 60,
	}
}

type mdSection struct {
	Heading string
	Body    string
}

// ChunkMarkdown 执行 UTF-8 字符安全、Markdown 标题感知、带重叠窗口与上下文头注入的生产级文档切片。
func ChunkMarkdown(tenantID, docID, docTitle, content string, opts ChunkOptions) []domain.DocumentChunk {
	if opts.MaxRunes <= 0 {
		opts.MaxRunes = 400
	}
	if opts.OverlapRunes < 0 || opts.OverlapRunes >= opts.MaxRunes {
		opts.OverlapRunes = opts.MaxRunes / 6
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.TrimSpace(normalized)
	if normalized == "" {
		return nil
	}

	sections := splitMarkdownSections(docTitle, normalized)
	var chunks []domain.DocumentChunk
	idx := 0

	for _, sec := range sections {
		pieces := splitSectionBody(sec.Body, opts.MaxRunes, opts.OverlapRunes)
		for _, p := range pieces {
			body := strings.TrimSpace(p)
			if body == "" {
				continue
			}
			// 上下文标题注入（Contextual Header Injection）：
			// 防止独立切片脱离原标题后丢失主语（例如正文只写“它会触发 429”，注入标题后明确知道是哪个模块）
			enriched := fmt.Sprintf("[文档: %s | 章节: %s]\n%s", docTitle, sec.Heading, body)
			chunks = append(chunks, domain.DocumentChunk{
				DocumentID:   docID,
				TenantID:     tenantID,
				ChunkIndex:   idx,
				SectionTitle: sec.Heading,
				Content:      enriched,
				SearchText:   BuildSearchText(enriched),
				TokenCount:   domain.EstimateTokens(enriched),
			})
			idx++
		}
	}
	return chunks
}

func splitMarkdownSections(defaultTitle, content string) []mdSection {
	lines := strings.Split(content, "\n")
	var sections []mdSection

	currentHeading := defaultTitle
	if strings.TrimSpace(currentHeading) == "" {
		currentHeading = "正文"
	}
	var buf []string

	flush := func() {
		body := strings.TrimSpace(strings.Join(buf, "\n"))
		buf = buf[:0]
		if body != "" {
			sections = append(sections, mdSection{Heading: currentHeading, Body: body})
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			headingText := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if headingText != "" {
				flush()
				currentHeading = headingText
				continue
			}
		}
		buf = append(buf, line)
	}
	flush()
	return sections
}

func splitSectionBody(body string, maxRunes, overlapRunes int) []string {
	if utf8.RuneCountInString(body) <= maxRunes {
		return []string{body}
	}

	// 优先按自然段落（双换行）聚合，避免硬切破坏完整句意
	rawParas := strings.Split(body, "\n\n")
	var paras []string
	for _, p := range rawParas {
		p = strings.TrimSpace(p)
		if p != "" {
			paras = append(paras, p)
		}
	}

	var result []string
	var cur strings.Builder
	curRunes := 0

	appendHardSlices := func(longText string) {
		rs := []rune(longText)
		step := maxRunes - overlapRunes
		if step <= 0 {
			step = maxRunes
		}
		for start := 0; start < len(rs); {
			end := start + maxRunes
			if end >= len(rs) {
				result = append(result, strings.TrimSpace(string(rs[start:])))
				break
			}
			// 尽量回退到最近的中英文句末标点或换行处切分
			cut := findSentenceBreak(rs, start, end)
			result = append(result, strings.TrimSpace(string(rs[start:cut])))
			nextStart := cut - overlapRunes
			if nextStart <= start {
				nextStart = start + step
			}
			start = nextStart
		}
	}

	for _, p := range paras {
		pRunes := utf8.RuneCountInString(p)
		if pRunes > maxRunes {
			if curRunes > 0 {
				result = append(result, strings.TrimSpace(cur.String()))
				cur.Reset()
				curRunes = 0
			}
			appendHardSlices(p)
			continue
		}

		if curRunes > 0 && curRunes+2+pRunes > maxRunes {
			prev := strings.TrimSpace(cur.String())
			result = append(result, prev)
			cur.Reset()
			curRunes = 0

			// 保留上一段尾部 OverlapRunes 作为上下文重叠衔接
			if overlapRunes > 0 {
				prevRunes := []rune(prev)
				if len(prevRunes) > overlapRunes {
					tail := strings.TrimSpace(string(prevRunes[len(prevRunes)-overlapRunes:]))
					if tail != "" && utf8.RuneCountInString(tail)+2+pRunes <= maxRunes {
						cur.WriteString(tail)
						cur.WriteString("\n")
						curRunes = utf8.RuneCountInString(tail) + 1
					}
				}
			}
		}

		if curRunes > 0 {
			cur.WriteString("\n\n")
			curRunes += 2
		}
		cur.WriteString(p)
		curRunes += pRunes
	}

	if curRunes > 0 {
		result = append(result, strings.TrimSpace(cur.String()))
	}
	return result
}

func findSentenceBreak(rs []rune, start, end int) int {
	minCut := start + (end-start)/2
	for i := end; i > minCut; i-- {
		switch rs[i-1] {
		case '。', '！', '？', '；', '.', '!', '?', '\n':
			return i
		}
	}
	return end
}

// BuildSearchText 将中英文混合文本预处理为适配 PostgreSQL `to_tsvector('simple', search_text)` 的分词词串：
//   - 英文 / 数字 / 代码标识 / 错误码（如 ERR_PGV_4092、Aether-X900、SetWriteDeadline）：保留完整小写词元，
//     同时拆出下划线/连字符子词，确保精确型号与子关键词都能命中！
//   - 中日韩（CJK）连续文本：拆分为重叠二元词（Bigram）与单字词元，无需额外安装 C 语言中文分词插件即可精准全文召回！
func BuildSearchText(text string) string {
	var tokens []string
	var asciiBuf []rune
	var cjkBuf []rune

	flushASCII := func() {
		if len(asciiBuf) == 0 {
			return
		}
		raw := strings.ToLower(string(asciiBuf))
		raw = strings.Trim(raw, "_-.")
		if raw != "" {
			tokens = append(tokens, raw)
			// 额外拆出由 _ / - / . 分隔的子词，兼容只搜 "4092" 或 "pgv" 的场景
			if strings.ContainsAny(raw, "_-.") {
				parts := strings.FieldsFunc(raw, func(r rune) bool {
					return r == '_' || r == '-' || r == '.'
				})
				for _, part := range parts {
					if len(part) >= 2 && part != raw {
						tokens = append(tokens, part)
					}
				}
			}
		}
		asciiBuf = asciiBuf[:0]
	}

	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		for i := 0; i < len(cjkBuf); i++ {
			tokens = append(tokens, string(cjkBuf[i]))
			if i+1 < len(cjkBuf) {
				tokens = append(tokens, string(cjkBuf[i:i+2]))
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.':
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()

	return strings.Join(tokens, " ")
}

// FormatVectorLiteral 将 []float32 格式化为 pgvector 原生字面量（如 "[0.123456,-0.045123,...]"）。
func FormatVectorLiteral(vec []float32) string {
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

// CosineSimilarity 计算两个等长向量的余弦相似度（范围 [-1, 1]，越大越相似）。
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// NormalizeVector 对向量执行 L2 单位归一化，并确保维度与目标维度一致（支持截断/补零后再归一化）。
func NormalizeVector(vec []float32, targetDim int) []float32 {
	out := make([]float32, targetDim)
	limit := len(vec)
	if limit > targetDim {
		limit = targetDim
	}
	copy(out, vec[:limit])

	var normSq float64
	for _, v := range out {
		normSq += float64(v) * float64(v)
	}
	if normSq == 0 {
		if targetDim > 0 {
			out[0] = 1
		}
		return out
	}
	inv := float32(1.0 / math.Sqrt(normSq))
	for i := range out {
		out[i] *= inv
	}
	return out
}
