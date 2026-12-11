package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

// UpstreamClient 为项目内部子系统（RAG Embedding 客户端、Agent ReAct 推理客户端）提供
// 复用 AetherGate 多上游权重路由 + 自动 Fallback + TTFT 超时保护的程序化调用能力。
// 当用户配置 AETHERGATE_OPENAI_BASE_URL 切换至真实 OpenAI/DeepSeek/Ollama 时，RAG 与 Agent 同步零代码切换！
type UpstreamClient struct {
	router *WeightedRouter
	client *http.Client
}

// ChatCallResult 携带非流式 LLM 推理响应及路由/费用元数据。
type ChatCallResult struct {
	Response     domain.ChatCompletionResponse
	ProviderName string
	FallbackUsed bool
	CostMicroUSD int64
	LatencyMs    int64
}

// NewUpstreamClient 创建复用 WeightedRouter 的内部上游客户端。
func NewUpstreamClient(router *WeightedRouter) *UpstreamClient {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
	return &UpstreamClient{
		router: router,
		client: &http.Client{Transport: tr, Timeout: 0},
	}
}

// CreateEmbeddings 通过多上游路由器批量生成向量（支持 429/5xx/超时自动切换备用通道）。
func (c *UpstreamClient) CreateEmbeddings(ctx context.Context, model string, inputs []string, dimensions int) ([][]float32, domain.Usage, error) {
	if len(inputs) == 0 {
		return nil, domain.Usage{}, nil
	}
	if strings.TrimSpace(model) == "" {
		model = "text-embedding-3-small"
	}

	candidates := c.router.Candidates(model)
	if len(candidates) == 0 {
		return nil, domain.Usage{}, domain.ErrNoUpstream
	}

	var lastErr error
	for _, p := range candidates {
		effectiveModel := model
		if p.ModelOverride != "" {
			effectiveModel = p.ModelOverride
		}
		payload := map[string]any{
			"model": effectiveModel,
			"input": inputs,
		}
		if dimensions > 0 {
			payload["dimensions"] = dimensions
		}

		bodyBytes, status, err := c.postJSON(ctx, p, "/v1/embeddings", payload)
		if err != nil {
			lastErr = err
			c.router.MarkFailure(p.Name, err.Error())
			if ctx.Err() != nil {
				return nil, domain.Usage{}, ctx.Err()
			}
			continue
		}
		if status == http.StatusTooManyRequests || status >= 500 {
			lastErr = fmt.Errorf("provider %s embeddings HTTP %d: %s", p.Name, status, truncateStr(string(bodyBytes), 200))
			c.router.MarkFailure(p.Name, lastErr.Error())
			continue
		}
		if status >= 400 {
			return nil, domain.Usage{}, fmt.Errorf("embeddings HTTP %d: %s", status, truncateStr(string(bodyBytes), 200))
		}

		var resp domain.EmbeddingResponse
		if err := json.Unmarshal(bodyBytes, &resp); err != nil {
			return nil, domain.Usage{}, fmt.Errorf("decode embeddings response: %w", err)
		}
		if len(resp.Data) != len(inputs) {
			return nil, domain.Usage{}, fmt.Errorf("embeddings count mismatch: want %d got %d", len(inputs), len(resp.Data))
		}
		c.router.MarkSuccess(p.Name)

		vectors := make([][]float32, len(inputs))
		for _, item := range resp.Data {
			if item.Index < 0 || item.Index >= len(inputs) {
				return nil, domain.Usage{}, fmt.Errorf("invalid embedding index %d", item.Index)
			}
			vectors[item.Index] = item.Embedding
		}
		return vectors, resp.Usage, nil
	}

	if lastErr != nil {
		return nil, domain.Usage{}, fmt.Errorf("%w: %v", domain.ErrUpstreamFailed, lastErr)
	}
	return nil, domain.Usage{}, domain.ErrUpstreamFailed
}

// ChatCompletion 执行单步非流式 Chat Completions（支持 OpenAI Tool Calling + 自动 Fallback）。
func (c *UpstreamClient) ChatCompletion(ctx context.Context, req domain.ChatCompletionRequest) (ChatCallResult, error) {
	if strings.TrimSpace(req.Model) == "" {
		req.Model = "gpt-4o-mini"
	}
	req.Stream = false

	candidates := c.router.Candidates(req.Model)
	if len(candidates) == 0 {
		return ChatCallResult{}, domain.ErrNoUpstream
	}

	start := time.Now()
	var lastErr error
	for idx, p := range candidates {
		reqCopy := req
		if p.ModelOverride != "" {
			reqCopy.Model = p.ModelOverride
		}

		bodyBytes, status, err := c.postJSON(ctx, p, "/v1/chat/completions", reqCopy)
		if err != nil {
			lastErr = err
			c.router.MarkFailure(p.Name, err.Error())
			if ctx.Err() != nil {
				return ChatCallResult{}, ctx.Err()
			}
			continue
		}
		if status == http.StatusTooManyRequests || status >= 500 {
			lastErr = fmt.Errorf("provider %s chat HTTP %d: %s", p.Name, status, truncateStr(string(bodyBytes), 200))
			c.router.MarkFailure(p.Name, lastErr.Error())
			continue
		}
		if status >= 400 {
			return ChatCallResult{}, fmt.Errorf("chat HTTP %d: %s", status, truncateStr(string(bodyBytes), 200))
		}

		var resp domain.ChatCompletionResponse
		if err := json.Unmarshal(bodyBytes, &resp); err != nil {
			return ChatCallResult{}, fmt.Errorf("decode chat response: %w", err)
		}
		if len(resp.Choices) == 0 {
			return ChatCallResult{}, errors.New("upstream returned empty choices")
		}
		c.router.MarkSuccess(p.Name)

		var promptTok, compTok int
		if resp.Usage != nil {
			promptTok = resp.Usage.PromptTokens
			compTok = resp.Usage.CompletionTokens
		}
		cost := domain.CalculateCostMicroUSD(promptTok, compTok, p.InputPriceMicroPer1M, p.OutputPriceMicroPer1M)
		return ChatCallResult{
			Response:     resp,
			ProviderName: p.Name,
			FallbackUsed: idx > 0,
			CostMicroUSD: cost,
			LatencyMs:    time.Since(start).Milliseconds(),
		}, nil
	}

	if lastErr != nil {
		return ChatCallResult{}, fmt.Errorf("%w: %v", domain.ErrUpstreamFailed, lastErr)
	}
	return ChatCallResult{}, domain.ErrUpstreamFailed
}

func (c *UpstreamClient) postJSON(ctx context.Context, p domain.ProviderConfig, path string, payload any) ([]byte, int, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	timeout := p.TTFTTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	// 非流式推理包含完整输出耗时，给足至少 30 秒或 3x TTFT 窗口
	reqTimeout := timeout * 3
	if reqTimeout < 30*time.Second {
		reqTimeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()

	endpoint := strings.TrimRight(p.BaseURL, "/") + path
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func truncateStr(s string, maxRunes int) string {
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "..."
}
