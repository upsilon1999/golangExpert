package gateway

import "time"

// ChatMessage 表示 OpenAI 兼容协议中的单条对话消息。
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// StreamOptions 对应 OpenAI Chat Completions 的 stream_options 字段。
// 生产网关必须自动注入 IncludeUsage: true，否则上游流式响应不会在尾包返回精确 Token 统计。
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ChatCompletionRequest 是 OpenAI 兼容的请求体。
type ChatCompletionRequest struct {
	Model         string         `json:"model"`
	Messages      []ChatMessage  `json:"messages"`
	Stream        bool           `json:"stream"`
	MaxTokens     int            `json:"max_tokens,omitempty"`
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
}

// Usage 表示一次 LLM 调用的 Token 消耗。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Delta 是流式响应中单个增量吐字片段。
type Delta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

// StreamChoice 是流式响应 choices 数组中的元素。
type StreamChoice struct {
	Index        int     `json:"index"`
	Delta        Delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// ChatCompletionChunk 是 SSE 流中每一行 `data: {...}` 对应的 JSON 结构。
type ChatCompletionChunk struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []StreamChoice `json:"choices"`
	Usage   *Usage         `json:"usage,omitempty"`
}

// BillingRecord 是流结束后异步写入账本的计费事件。
// 注意：金额严格使用整数 MicroUSD（1 USD = 1,000,000 MicroUSD），严禁使用 float64 累加金钱产生精度漂移。
type BillingRecord struct {
	RequestID        string
	TenantID         string
	ProviderName     string
	Model            string
	PromptTokens     int
	CompletionTokens int
	Estimated        bool  // 若客户端中途断连未收到上游 usage，则用本地估算兜底并标记 true
	ClientCanceled   bool  // 记录是否由客户端主动断连中止
	CostMicroUSD     int64 // 单位：百万分之一美元（1e-6 USD）
	TTFT             time.Duration
	TotalLatency     time.Duration
	CreatedAt        time.Time
}

// ModelPricing 定义某模型的输入/输出单价（单位：每 100 万 Token 对应的 MicroUSD，等价于美元/M * 1_000_000）。
// 例如：输入 $2.50 / 1M tokens -> InputPerMillionMicroUSD = 2_500_000，
// 换算下来每 1 个 Token 恰好是 2.5 MicroUSD（计算时先乘再除 1_000_000 保证整数精度）。
type ModelPricing struct {
	InputPerMillionMicroUSD  int64
	OutputPerMillionMicroUSD int64
}

// CalcCostMicroUSD 使用纯整数运算计算 Token 费用，避免 float64 浮点舍入误差。
func (p ModelPricing) CalcCostMicroUSD(promptTokens, completionTokens int) int64 {
	// 向上取整到 1 MicroUSD（防止小请求被整除归零导致“蚂蚁搬家式白嫖”）。
	inCost := (int64(promptTokens)*p.InputPerMillionMicroUSD + 999_999) / 1_000_000
	outCost := (int64(completionTokens)*p.OutputPerMillionMicroUSD + 999_999) / 1_000_000
	return inCost + outCost
}

// EstimateTokens 提供零外部依赖的 Token 粗估函数（生产环境可替换为 tiktoken-go）。
// 经验法则：英文约 4 字符 ≈ 1 Token，中文约 1~1.5 汉字 ≈ 1 Token；按 rune 计数取保守上限防止低估。
func EstimateTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	var asciiCount, nonASCIICount int
	for _, r := range text {
		if r < 128 {
			asciiCount++
		} else {
			nonASCIICount++
		}
	}
	// 英文按每 4 字符 1 token，中文/多字节字符按每字 1.5 token（保守估高，避免限流预扣不足）。
	est := (asciiCount+3)/4 + (nonASCIICount*3+1)/2
	if est < 1 {
		return 1
	}
	return est
}
