package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// MockFailMode 控制 Mock LLM 上游的故障注入模式。
type MockFailMode string

const (
	MockModeOK       MockFailMode = "ok"
	MockMode429      MockFailMode = "429"
	MockMode500      MockFailMode = "500"
	MockModeSlowTTFT MockFailMode = "slow_ttft"
)

// MockLLMServer 是一个内置、零外部依赖的 OpenAI 兼容上游模拟器。
// 它可以模拟 SSE 流式逐字输出、429 限流、500 故障、首字慢延迟，并精准统计实际生成了多少 Chunk，
// 用于在实验中用铁证验证“客户端断连后，上游是否真的立刻停止吐字止损”。
type MockLLMServer struct {
	Name       string
	FailMode   MockFailMode
	TTFTDelay  time.Duration
	ChunkDelay time.Duration
	Tokens     []string

	TotalRequests   atomic.Int64
	GeneratedChunks atomic.Int64
	CanceledStreams atomic.Int64
}

// NewMockLLMServer 创建默认可用的 Mock LLM 服务。
func NewMockLLMServer(name string, chunkDelay time.Duration) *MockLLMServer {
	return &MockLLMServer{
		Name:       name,
		FailMode:   MockModeOK,
		ChunkDelay: chunkDelay,
		Tokens: []string{
			"LLM ", "Gateway ", "通过 ", "SSE ", "与 ", "http.Flusher ",
			"实现 ", "零缓冲 ", "流式 ", "转发，", "并利用 ", "r.Context() ",
			"在客户端 ", "断连时 ", "立即 ", "取消 ", "上游 ", "推理 ",
			"以停止 ", "Token ", "计费。",
		},
	}
}

// ServeHTTP 实现标准 http.Handler，暴露 /v1/chat/completions。
func (m *MockLLMServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
		http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
		return
	}
	m.TotalRequests.Add(1)

	var req ChatCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":{"message":"invalid json payload"}}`, http.StatusBadRequest)
		return
	}
	if len(req.Messages) == 0 {
		http.Error(w, `{"error":{"message":"messages must not be empty"}}`, http.StatusBadRequest)
		return
	}

	// 故障注入：在写入 200 OK 之前返回 429 / 500 或模拟首字超时。
	switch m.FailMode {
	case MockMode429:
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"upstream %s rate limited (429)","type":"rate_limit_error"}}`, m.Name)
		return
	case MockMode500:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"upstream %s internal error (500)","type":"server_error"}}`, m.Name)
		return
	case MockModeSlowTTFT:
		delay := m.TTFTDelay
		if delay <= 0 {
			delay = 2 * time.Second
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			m.CanceledStreams.Add(1)
			return
		}
	}

	if m.TTFTDelay > 0 && m.FailMode == MockModeOK {
		select {
		case <-time.After(m.TTFTDelay):
		case <-r.Context().Done():
			m.CanceledStreams.Add(1)
			return
		}
	}

	promptTokens := 0
	for _, msg := range req.Messages {
		promptTokens += EstimateTokens(msg.Content)
	}

	if !req.Stream {
		fullText := strings.Join(m.Tokens, "")
		compTokens := len(m.Tokens) * 2
		resp := map[string]any{
			"id":      fmt.Sprintf("chatcmpl-%s", m.Name),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]string{
						"role":    "assistant",
						"content": fullText,
					},
					"finish_reason": "stop",
				},
			},
			"usage": Usage{
				PromptTokens:     promptTokens,
				CompletionTokens: compTokens,
				TotalTokens:      promptTokens + compTokens,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 流式 SSE 响应头：禁用缓冲是所有 SSE 服务的铁律。
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Upstream-Provider", m.Name)

	rc := http.NewResponseController(w)
	// 清除单连接写超时，防止长流式生成被服务器默认 WriteTimeout 掐断。
	_ = rc.SetWriteDeadline(time.Time{})

	chunkID := fmt.Sprintf("chatcmpl-%s-%d", m.Name, time.Now().UnixNano())
	sentTokens := 0

	for i, tok := range m.Tokens {
		// 关键检查：每一帧吐字前都检查 r.Context().Done()！
		// 当网关因为下游客户端断开而取消上游请求时，这里会立即退出，停止继续生成 Token。
		select {
		case <-r.Context().Done():
			m.CanceledStreams.Add(1)
			return
		default:
		}

		if m.ChunkDelay > 0 {
			timer := time.NewTimer(m.ChunkDelay)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				m.CanceledStreams.Add(1)
				return
			}
		}

		delta := Delta{Content: tok}
		if i == 0 {
			delta.Role = "assistant"
		}
		chunk := ChatCompletionChunk{
			ID:      chunkID,
			Object:  "chat.completion.chunk",
			Created: time.Now().Unix(),
			Model:   req.Model,
			Choices: []StreamChoice{
				{Index: 0, Delta: delta},
			},
		}
		payload, _ := json.Marshal(chunk)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			m.CanceledStreams.Add(1)
			return
		}
		if err := rc.Flush(); err != nil {
			m.CanceledStreams.Add(1)
			return
		}
		m.GeneratedChunks.Add(1)
		sentTokens += EstimateTokens(tok)
	}

	// 发送结束帧（finish_reason = "stop"）
	stop := "stop"
	endChunk := ChatCompletionChunk{
		ID:      chunkID,
		Object:  "chat.completion.chunk",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []StreamChoice{{Index: 0, FinishReason: &stop}},
	}
	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
		endChunk.Usage = &Usage{
			PromptTokens:     promptTokens,
			CompletionTokens: sentTokens,
			TotalTokens:      promptTokens + sentTokens,
		}
	}
	endPayload, _ := json.Marshal(endChunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", endPayload)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	_ = rc.Flush()
}
