package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// GatewayConfig 控制 LLM 网关核心参数。
type GatewayConfig struct {
	DefaultMaxTokens int           // 请求未传 max_tokens 时用于 TPM 预扣的默认预算
	ChunkIdleTimeout time.Duration // 流式传输中单帧最大静默超时（防僵尸流挂死连接）
	DefaultPolicy    QuotaPolicy
}

// Gateway 是生产级精简版 LLM 统一网关，整合了：
// - RPM + TPM 两阶段限流（Reserve + Reconcile）
// - 多上游权重路由 + 首字节前自动 Fallback
// - SSE 零缓冲流式透传（ResponseController.Flush + 无 64KB 截断隐患的 bufio.Reader）
// - 客户端断连 Context 级联取消上游止损 + 部分已生成 Token 兜底计费
// - 异步非阻塞计费账本
type Gateway struct {
	router  *WeightedRouter
	limiter QuotaLimiter
	billing *AsyncBillingLedger
	client  *http.Client
	cfg     GatewayConfig
	reqSeq  atomic.Int64
}

// NewGateway 创建 LLM 网关。注意：http.Client.Timeout 必须为 0！
// 原因：http.Client.Timeout 是“整个请求+响应体读完”的总超时，若设为 30s，长流式对话会在第 30 秒被硬掐断！
// 正确做法是用 Transport.DialContext / ResponseHeaderTimeout + 每帧读取超时精细控制。
func NewGateway(router *WeightedRouter, limiter QuotaLimiter, billing *AsyncBillingLedger, cfg GatewayConfig) *Gateway {
	if cfg.DefaultMaxTokens <= 0 {
		cfg.DefaultMaxTokens = 256
	}
	if cfg.ChunkIdleTimeout <= 0 {
		cfg.ChunkIdleTimeout = 15 * time.Second
	}
	if cfg.DefaultPolicy.RPM == 0 && cfg.DefaultPolicy.TPM == 0 {
		cfg.DefaultPolicy = QuotaPolicy{RPM: 60, TPM: 100_000}
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 50,
		IdleConnTimeout:     90 * time.Second,
		// 严禁在这里设死全局短 Timeout；首字超时由每个 Upstream 的 TTFTTimeout 单独控制。
	}

	return &Gateway{
		router:  router,
		limiter: limiter,
		billing: billing,
		client:  &http.Client{Transport: transport, Timeout: 0},
		cfg:     cfg,
	}
}

// ServeHTTP 处理 OpenAI 兼容入口：POST /v1/chat/completions。
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
		http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
		return
	}
	startTime := time.Now()

	// 1. 限制请求体最大体积（防恶意超大 Prompt OOM 攻击），并解析请求。
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 2<<20)) // 2MB 上限
	if err != nil {
		http.Error(w, `{"error":{"message":"failed to read body"}}`, http.StatusBadRequest)
		return
	}
	var req ChatCompletionRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil || len(req.Messages) == 0 {
		http.Error(w, `{"error":{"message":"invalid chat completion request"}}`, http.StatusBadRequest)
		return
	}
	if req.Model == "" {
		req.Model = "gpt-4o-mini"
	}

	tenantID := r.Header.Get("X-Tenant-ID")
	if tenantID == "" {
		tenantID = "tenant-default"
	}
	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = fmt.Sprintf("req-%d-%d", time.Now().UnixNano(), g.reqSeq.Add(1))
	}

	// 2. 估算 Prompt Token + 预留 Output Token 预算，执行第一阶段 RPM + TPM 原子预扣。
	estPromptTokens := 0
	for _, m := range req.Messages {
		estPromptTokens += EstimateTokens(m.Content)
	}
	reserveOutput := req.MaxTokens
	if reserveOutput <= 0 {
		reserveOutput = g.cfg.DefaultMaxTokens
	}
	estimatedTotal := estPromptTokens + reserveOutput

	var reservation QuotaReservation
	if g.limiter != nil {
		decision, err := g.limiter.Reserve(r.Context(), tenantID, estimatedTotal, g.cfg.DefaultPolicy)
		if err != nil {
			http.Error(w, `{"error":{"message":"rate limiter unavailable"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("X-RateLimit-Remaining-Requests", strconv.Itoa(decision.RemainingRPM))
		w.Header().Set("X-RateLimit-Remaining-Tokens", strconv.Itoa(decision.RemainingTPM))
		if !decision.Allowed {
			w.Header().Set("Retry-After", strconv.Itoa(decision.RetryAfterSec))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"%s","type":"rate_limit_error"}}`, decision.Reason)
			return
		}
		reservation = decision.Reservation
	}

	// 强制开启上游流式 usage 返回，以便在流结束时拿到精确账单数据。
	if req.Stream {
		req.StreamOptions = &StreamOptions{IncludeUsage: true}
	}
	forwardPayload, err := json.Marshal(req)
	if err != nil {
		g.reconcileBestEffort(reservation, 0)
		http.Error(w, `{"error":{"message":"marshal forward request failed"}}`, http.StatusInternalServerError)
		return
	}

	// 3. 获取有序候选上游列表，执行“首字节前自动 Fallback”拨号！
	//    核心红线：一旦某一上游返回 200 OK 且我们开始向客户端写响应头，就绝不能再做透明 Fallback。
	candidates, err := g.router.PlanCandidates()
	if err != nil {
		g.reconcileBestEffort(reservation, 0)
		http.Error(w, `{"error":{"message":"no upstream available"}}`, http.StatusServiceUnavailable)
		return
	}

	var (
		chosenUpstream Upstream
		upstreamResp   *http.Response
		cancelUpstream context.CancelFunc
		lastErr        error
	)

	for _, candidate := range candidates {
		// 若客户端在尝试前就已经取消，立刻止损退出，绝不浪费下一次上游调用！
		if r.Context().Err() != nil {
			g.reconcileBestEffort(reservation, 0)
			return
		}

		resp, cancel, callErr := g.dialUpstream(r.Context(), candidate, forwardPayload)
		if callErr == nil {
			chosenUpstream = candidate
			upstreamResp = resp
			cancelUpstream = cancel
			g.router.MarkHealthy(candidate.Name)
			break
		}

		lastErr = callErr
		// 客户端自己主动取消的请求，不要把上游标记为不健康，也不要 Fallback！
		if errors.Is(r.Context().Err(), context.Canceled) {
			g.reconcileBestEffort(reservation, 0)
			return
		}

		var uErr *UpstreamError
		if errors.As(callErr, &uErr) && uErr.StatusCode > 0 && !IsRetryableStatus(uErr.StatusCode) {
			// 非重试型客户端错误（400/401/403/404）：直接透传给调用方，不触发 Fallback！
			g.reconcileBestEffort(reservation, 0)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(uErr.StatusCode)
			_, _ = w.Write([]byte(uErr.Body))
			return
		}

		// 可重试错误（429 / 5xx / 网络或 TTFT 超时）：标记冷却并立刻尝试下一个备用上游！
		g.router.MarkUnhealthy(candidate.Name)
	}

	if upstreamResp == nil {
		// 所有候选上游均失败：全额退还预扣的 TPM，返回 502。
		g.reconcileBestEffort(reservation, 0)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"all upstreams failed: %s"}}`, lastErr)
		return
	}
	defer func() {
		_ = upstreamResp.Body.Close()
		cancelUpstream()
	}()

	// 4. 分流处理：非流式 JSON vs 流式 SSE 代理。
	if !req.Stream {
		g.handleNonStreaming(w, chosenUpstream, upstreamResp, requestID, tenantID, req.Model, estPromptTokens, reservation, startTime)
		return
	}

	g.handleStreamingSSE(w, r, chosenUpstream, upstreamResp, cancelUpstream, requestID, tenantID, req.Model, estPromptTokens, reservation, startTime)
}

// dialUpstream 向单个上游发起请求，并严格控制 TTFT 首字响应头超时。
func (g *Gateway) dialUpstream(parentCtx context.Context, u Upstream, payload []byte) (*http.Response, context.CancelFunc, error) {
	// 从 parentCtx（即客户端的 r.Context()）派生：客户端一旦断开，上游请求瞬间取消！
	streamCtx, streamCancel := context.WithCancel(parentCtx)

	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, u.BaseURL+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		streamCancel()
		return nil, nil, &UpstreamError{Provider: u.Name, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if u.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+u.APIKey)
	}

	// 只对“等待上游返回响应头（TTFT）”设置倒计时，而不是对整个长流设死超时！
	ttft := u.TTFTTimeout
	if ttft <= 0 {
		ttft = 10 * time.Second
	}
	ttftTimer := time.AfterFunc(ttft, streamCancel)

	resp, err := g.client.Do(req)
	ttftTimer.Stop() // 响应头已到达！立即停止 TTFT 定时器，后续流式传输不再受 TTFT 限制。
	if err != nil {
		streamCancel()
		return nil, nil, &UpstreamError{Provider: u.Name, Err: err}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		streamCancel()
		return nil, nil, &UpstreamError{
			Provider:   u.Name,
			StatusCode: resp.StatusCode,
			Body:       string(errBody),
		}
	}

	return resp, streamCancel, nil
}

func (g *Gateway) handleNonStreaming(
	w http.ResponseWriter,
	u Upstream,
	resp *http.Response,
	requestID, tenantID, model string,
	estPromptTokens int,
	reservation QuotaReservation,
	startTime time.Time,
) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		g.reconcileBestEffort(reservation, estPromptTokens)
		http.Error(w, `{"error":{"message":"read upstream body failed"}}`, http.StatusBadGateway)
		return
	}

	var parsed struct {
		Usage *Usage `json:"usage"`
	}
	_ = json.Unmarshal(raw, &parsed)

	promptTokens := estPromptTokens
	compTokens := 0
	estimated := true
	if parsed.Usage != nil {
		promptTokens = parsed.Usage.PromptTokens
		compTokens = parsed.Usage.CompletionTokens
		estimated = false
	}

	g.reconcileBestEffort(reservation, promptTokens+compTokens)
	g.emitBilling(BillingRecord{
		RequestID:        requestID,
		TenantID:         tenantID,
		ProviderName:     u.Name,
		Model:            model,
		PromptTokens:     promptTokens,
		CompletionTokens: compTokens,
		Estimated:        estimated,
		CostMicroUSD:     u.Pricing.CalcCostMicroUSD(promptTokens, compTokens),
		TTFT:             time.Since(startTime),
		TotalLatency:     time.Since(startTime),
		CreatedAt:        time.Now(),
	})

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Selected-Provider", u.Name)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (g *Gateway) handleStreamingSSE(
	w http.ResponseWriter,
	r *http.Request,
	u Upstream,
	resp *http.Response,
	cancelUpstream context.CancelFunc,
	requestID, tenantID, model string,
	estPromptTokens int,
	reservation QuotaReservation,
	startTime time.Time,
) {
	// 关键响应头：告诉客户端与所有中间代理（Nginx/Envoy/CDN）禁止缓冲，立刻透传每一帧！
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Selected-Provider", u.Name)
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	// 解除可能继承自 http.Server 的写超时限制，改为每帧动态控制写背压。
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.Flush()

	// 防僵尸流：如果上游吐出首帧后突然卡死静默超过 ChunkIdleTimeout，主动取消上游连接释放协程！
	var idleTimedOut atomic.Bool
	idleTimer := time.AfterFunc(g.cfg.ChunkIdleTimeout, func() {
		idleTimedOut.Store(true)
		cancelUpstream()
	})
	defer idleTimer.Stop()

	// 使用 bufio.Reader.ReadBytes('\n') 而非 bufio.Scanner：
	// bufio.Scanner 默认 64KB 单行上限会在大模型输出超长 JSON / Function Call 时直接报错中断！
	reader := bufio.NewReaderSize(resp.Body, 16*1024)

	var (
		firstTokenAt   time.Time
		upstreamUsage  *Usage
		streamedText   strings.Builder
		clientCanceled bool
	)

	for {
		// 先检查客户端是否已经主动断开（例如点击了“停止生成”按钮）。
		if r.Context().Err() != nil {
			clientCanceled = true
			break
		}

		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			// 每次收到上游新字节就重置帧间静默计时器，保证正常长对话永不被误杀！
			idleTimer.Reset(g.cfg.ChunkIdleTimeout)

			// 旁路解析 SSE data 帧：既收集已吐出文本（用于断连兜底计费），又捕获尾包精确 usage。
			trimmed := strings.TrimSpace(string(line))
			if strings.HasPrefix(trimmed, "data:") {
				dataPayload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if dataPayload != "" && dataPayload != "[DONE]" {
					var chunk ChatCompletionChunk
					if err := json.Unmarshal([]byte(dataPayload), &chunk); err == nil {
						for _, ch := range chunk.Choices {
							if ch.Delta.Content != "" {
								if firstTokenAt.IsZero() {
									firstTokenAt = time.Now()
								}
								streamedText.WriteString(ch.Delta.Content)
							}
						}
						if chunk.Usage != nil {
							upstreamUsage = chunk.Usage
						}
					}
				}
			}

			// 将原汁原味的 SSE 行立刻写给下游客户端并 Flush！
			// 这里天然形成 TCP 级背压：如果客户端读得极慢，TCP 发送缓冲区满后 Write/Flush 会自然阻塞，
			// 进而减缓我们从上游 resp.Body 读取的速度，防止网关内存被上游狂吐的数据撑爆 OOM！
			if _, writeErr := w.Write(line); writeErr != nil {
				clientCanceled = true
				break
			}
			// 仅在空行（SSE 事件边界）或 data 行后立即 Flush，保证低延迟同时减少无效系统调用。
			if trimmed == "" || strings.HasPrefix(trimmed, "data:") {
				if flushErr := rc.Flush(); flushErr != nil {
					clientCanceled = true
					break
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if idleTimedOut.Load() {
				// 首字节后上游假死超时：不能透明 Fallback，向客户端发一条结构化错误事件后优雅收敛。
				_, _ = fmt.Fprint(w, "event: error\ndata: {\"error\":{\"code\":\"upstream_chunk_idle_timeout\",\"partial\":true}}\n\n")
				_ = rc.Flush()
				break
			}
			if r.Context().Err() != nil {
				clientCanceled = true
			}
			break
		}
	}

	// 流结束后（无论正常完成还是客户端中途断连），执行两件必须完成的收尾工作：
	// 1. 准确核算 Token（优先用上游精确 usage；若中途断连未收到 usage，按已吐出内容本地估算兜底！）
	// 2. 使用独立短超时 Context 回补 Redis 配额 + 投递异步计费事件（注意：不能用已取消的 r.Context()！）
	promptTokens := estPromptTokens
	compTokens := EstimateTokens(streamedText.String())
	estimated := true
	if upstreamUsage != nil {
		promptTokens = upstreamUsage.PromptTokens
		compTokens = upstreamUsage.CompletionTokens
		estimated = false
	}

	g.reconcileBestEffort(reservation, promptTokens+compTokens)

	ttft := time.Duration(0)
	if !firstTokenAt.IsZero() {
		ttft = firstTokenAt.Sub(startTime)
	}
	g.emitBilling(BillingRecord{
		RequestID:        requestID,
		TenantID:         tenantID,
		ProviderName:     u.Name,
		Model:            model,
		PromptTokens:     promptTokens,
		CompletionTokens: compTokens,
		Estimated:        estimated,
		ClientCanceled:   clientCanceled,
		CostMicroUSD:     u.Pricing.CalcCostMicroUSD(promptTokens, compTokens),
		TTFT:             ttft,
		TotalLatency:     time.Since(startTime),
		CreatedAt:        time.Now(),
	})
}

// reconcileBestEffort 必须使用 context.WithoutCancel 或独立超时 Context！
// 这是 AI 写出最高频的隐蔽 Bug：如果客户端断连导致 r.Context() 已经 Canceled，
// 直接拿 r.Context() 去调 Redis Reconcile，会立刻报 context canceled 导致配额永远无法退还！
func (g *Gateway) reconcileBestEffort(res QuotaReservation, actualTokens int) {
	if g.limiter == nil || res.TenantID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = g.limiter.Reconcile(ctx, res, actualTokens)
}

func (g *Gateway) emitBilling(rec BillingRecord) {
	if g.billing == nil {
		return
	}
	g.billing.Enqueue(rec)
}
