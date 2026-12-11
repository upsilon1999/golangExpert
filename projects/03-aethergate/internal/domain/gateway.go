package domain

import (
	"strings"
	"time"
	"unicode"
)

// -----------------------------------------------------------------------------
// OpenAI 兼容协议核心 DTO（Chat Completions & Embeddings & Models）
// -----------------------------------------------------------------------------

type ToolFunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type ToolDefinition struct {
	Type     string          `json:"type"` // "function"
	Function ToolFunctionDef `json:"function"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"` // "function"
	Function ToolCallFunction `json:"function"`
}

type ChatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Name       string     `json:"name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type ChatCompletionRequest struct {
	Model         string           `json:"model"`
	Messages      []ChatMessage    `json:"messages"`
	Tools         []ToolDefinition `json:"tools,omitempty"`
	ToolChoice    any              `json:"tool_choice,omitempty"`
	Stream        bool             `json:"stream,omitempty"`
	StreamOptions *StreamOptions   `json:"stream_options,omitempty"`
	MaxTokens     int              `json:"max_tokens,omitempty"`
	Temperature   *float64         `json:"temperature,omitempty"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type ChatCompletionChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type ChatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"`
	Created int64                  `json:"created"`
	Model   string                 `json:"model"`
	Choices []ChatCompletionChoice `json:"choices"`
	Usage   *Usage                 `json:"usage,omitempty"`
}

type ChatStreamDelta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

type ChatStreamChoice struct {
	Index        int             `json:"index"`
	Delta        ChatStreamDelta `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
}

type ChatCompletionChunk struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	Model   string             `json:"model"`
	Choices []ChatStreamChoice `json:"choices"`
	Usage   *Usage             `json:"usage,omitempty"`
}

type EmbeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type EmbeddingData struct {
	Object    string    `json:"object"`
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

type EmbeddingResponse struct {
	Object string          `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  Usage           `json:"usage"`
}

// -----------------------------------------------------------------------------
// 上游 Provider 路由模型与配额限流领域模型
// -----------------------------------------------------------------------------

// ProviderConfig 描述一个上游大模型推理通道（支持 MockLLM / OpenAI / DeepSeek / Ollama）。
type ProviderConfig struct {
	Name                   string        `json:"name"`
	BaseURL                string        `json:"base_url"`                 // 例如 http://127.0.0.1:8084/primary 或 https://api.openai.com
	APIKey                 string        `json:"-"`                        // 仅内存保留，严禁序列化暴露
	ModelOverride          string        `json:"model_override,omitempty"` // 若上游使用不同模型名（如本地 Ollama 的 qwen2.5:7b），自动重写
	Models                 []string      `json:"models,omitempty"`         // 支持的逻辑模型列表，为空或含 "*" 表示通配
	Priority               int           `json:"priority"`                 // 优先级：数值越小优先级越高（1=主层, 2=降级备胎层）
	Weight                 int           `json:"weight"`                   // 同优先级组内的权重负载均衡权重
	TTFTTimeout            time.Duration `json:"ttft_timeout"`             // 首字节响应头超时（独立于长流总耗时）
	Cooldown               time.Duration `json:"cooldown"`                 // 触发 429/5xx 后的熔断冷却期
	InputPriceMicroPer1M   int64         `json:"input_price_micro_per_1m"`
	OutputPriceMicroPer1M  int64         `json:"output_price_micro_per_1m"`
}

// SupportsModel 判断当前上游是否支持请求的逻辑模型名。
func (p ProviderConfig) SupportsModel(model string) bool {
	if len(p.Models) == 0 {
		return true
	}
	for _, m := range p.Models {
		if m == "*" || strings.EqualFold(m, model) {
			return true
		}
	}
	return false
}

// ProviderStatus 用于运维观测接口展示各上游当前健康状态与冷却倒计时。
type ProviderStatus struct {
	Name          string     `json:"name"`
	BaseURL       string     `json:"base_url"`
	Priority      int        `json:"priority"`
	Weight        int        `json:"weight"`
	Healthy       bool       `json:"healthy"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

// QuotaPolicy 定义租户的分钟级双维度限流配额。
type QuotaPolicy struct {
	RPM int
	TPM int
}

// QuotaReservation 是阶段一 Reserve 颁发的预扣凭证，流式结束/断连后必须用其调用 Reconcile 回补。
type QuotaReservation struct {
	TenantID       string
	WindowBucket   int64
	ReservedTokens int
}

// QuotaDecision 是限流器的单次判定结果。
type QuotaDecision struct {
	Allowed       bool
	Reason        string // "" | "rpm_exceeded" | "tpm_exceeded"
	RemainingRPM  int
	RemainingTPM  int
	RetryAfterSec int
	Reservation   QuotaReservation
}

// EstimateTokens 是零外部依赖的本地中英文混合 Token 启发式估算函数：
// - 中文/日韩字符（CJK）：经验约 1.5 ~ 2 字符 ≈ 1~1.5 Token，保守按 1 CJK 字符 ≈ 1.5 Token（防低估漏限流）
// - 英文/代码 ASCII：经验约 4 字节 ≈ 1 Token
// 该函数用于：1) 流式前 TPM 预扣估算；2) 客户端中途断连后对已吐字内容做防白嫖兜底计费。
func EstimateTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	var cjkCount, otherRunes int
	for _, r := range text {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjkCount++
		} else {
			otherRunes++
		}
	}
	// 保守向上取整
	tokens := (cjkCount*3+1)/2 + (otherRunes+3)/4
	if tokens < 1 {
		return 1
	}
	return tokens
}
