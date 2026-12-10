package domain

import "time"

// UsageRecord 表示一条不可变的 LLM 调用计费账单记录。
// 财务红线：CostMicroUSD 使用整数 int64 表示“百万分之一美元”（1 USD = 1,000,000 MicroUSD），
// 绝不使用 float64 累加金额，彻底消除 IEEE-754 浮点精度漂移。
type UsageRecord struct {
	ID               int64     `json:"id"`
	RequestID        string    `json:"request_id"`
	TenantID         string    `json:"tenant_id"`
	APIKeyID         int64     `json:"api_key_id"`
	Endpoint         string    `json:"endpoint"` // "/v1/chat/completions" | "/v1/embeddings"
	Model            string    `json:"model"`
	Provider         string    `json:"provider"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CostMicroUSD     int64     `json:"cost_micro_usd"`
	TTFTMs           int64     `json:"ttft_ms"`
	LatencyMs        int64     `json:"latency_ms"`
	StatusCode       int       `json:"status_code"`
	IsStream         bool      `json:"is_stream"`
	Estimated        bool      `json:"estimated"`       // 客户端中途断连或上游未返回 usage 时为 true
	ClientCanceled   bool      `json:"client_canceled"` // 客户端主动断开流触发止损时为 true
	FallbackUsed     bool      `json:"fallback_used"`   // 本次请求是否经历了上游自动降级切换
	CreatedAt        time.Time `json:"created_at"`
}

// UsageSummary 是租户维度的聚合账单统计视图。
type UsageSummary struct {
	TenantID              string `json:"tenant_id"`
	TotalRequests         int64  `json:"total_requests"`
	TotalPromptTokens     int64  `json:"total_prompt_tokens"`
	TotalCompletionTokens int64  `json:"total_completion_tokens"`
	TotalTokens           int64  `json:"total_tokens"`
	TotalCostMicroUSD     int64  `json:"total_cost_micro_usd"`
	TotalCostUSD          string `json:"total_cost_usd"` // 精确格式化字符串，仅用于展示
	FallbackRequests      int64  `json:"fallback_requests"`
	CanceledRequests      int64  `json:"canceled_requests"`
}

// CalculateCostMicroUSD 使用纯整数运算并向上取整计算 Token 费用（单位：MicroUSD）。
// 参数 inputPricePer1M / outputPricePer1M 同样以 MicroUSD / 1M Tokens 表示
// （例如 $0.15 / 1M tokens = 150,000 MicroUSD / 1M tokens）。
func CalculateCostMicroUSD(promptTokens, completionTokens int, inputPricePer1M, outputPricePer1M int64) int64 {
	var total int64
	if promptTokens > 0 && inputPricePer1M > 0 {
		// 整数向上取整公式：(a*b + 1_000_000 - 1) / 1_000_000，防止微小调用归零造成漏计
		total += (int64(promptTokens)*inputPricePer1M + 999_999) / 1_000_000
	}
	if completionTokens > 0 && outputPricePer1M > 0 {
		total += (int64(completionTokens)*outputPricePer1M + 999_999) / 1_000_000
	}
	return total
}

// FormatMicroUSD 将整数 MicroUSD 精确格式化为美元字符串（例如 1250 -> "0.001250"），不经过 float64。
func FormatMicroUSD(micro int64) string {
	neg := micro < 0
	if neg {
		micro = -micro
	}
	dollars := micro / 1_000_000
	rem := micro % 1_000_000

	// 手动补齐 6 位小数，避免 fmt.Sprintf("%f", float64) 精度损耗
	var digits [6]byte
	for i := 5; i >= 0; i-- {
		digits[i] = byte('0' + rem%10)
		rem /= 10
	}
	var out string
	if neg {
		out = "-"
	}
	// 拼接整数部分
	if dollars == 0 {
		out += "0"
	} else {
		var intBuf [20]byte
		pos := len(intBuf)
		for dollars > 0 {
			pos--
			intBuf[pos] = byte('0' + dollars%10)
			dollars /= 10
		}
		out += string(intBuf[pos:])
	}
	return out + "." + string(digits[:])
}
