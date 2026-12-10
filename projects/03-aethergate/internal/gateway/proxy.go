package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// EngineConfig 控制 LLM Gateway 核心流式与超时参数。
type EngineConfig struct {
	DefaultMaxTokens int           // 请求未传 max_tokens 时用于 TPM 预扣的默认输出预算
	ChunkIdleTimeout time.Duration // SSE 流式传输单帧最大静默超时（防上游半途假死）
}

// Engine 是 AetherGate 统一大模型网关核心引擎，整合：
//   - 两阶段 RPM + TPM 限流（预估预扣 Reserve + 流后独立 Context 回补 Reconcile）
//   - 多上游权重路由 + 冷却熔断 + 首字节前自动 Fallback（严格禁止 4xx/首字节后误切）
//   - SSE 零缓冲流式代理（ResponseController.Flush + bufio.Reader 无 64KB 截断 + TCP 背压）
//   - 客户端断连 r.Context() 级联取消上游止损 + 已吐出 Token 兜底估算防白嫖
//   - 非阻塞异步计费（整数 MicroUSD）+ Prometheus / OTel 观测
type Engine struct {
	router  *WeightedRouter
	limiter domain.QuotaLimiter
	billing domain.BillingRecorder
	metrics *telemetry.Metrics
	log     *slog.Logger
	client  *http.Client
	cfg     EngineConfig
	tracer  trace.Tracer
}

// upstreamError 区分可降级故障（429/5xx/超时/网络错）与不可降级客户端错误（400/401/403/404）。
type upstreamError struct {
	Provider   string
	StatusCode int
	Body       string
	Err        error
}

func (e *upstreamError) Error() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("provider=%s status=%d", e.Provider, e.StatusCode)
	}
	return fmt.Sprintf("provider=%s err=%v", e.Provider, e.Err)
}

func (e *upstreamError) isRetryable() bool {
	if e.StatusCode == 0 {
		return true // 网络/拨号/TTFT 超时
	}
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

func (e *upstreamError) reasonTag() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("http_%d", e.StatusCode)
	}
	if errors.Is(e.Err, context.Canceled) || errors.Is(e.Err, context.DeadlineExceeded) {
		return "ttft_timeout"
	}
	return "network_error"
}

// NewEngine 构建 LLM 网关引擎。
// 生产红线：http.Client.Timeout 必须为 0！
// 原因：Timeout 是涵盖整个响应体读完的总时长，一旦设成 30s 就会拦腰斩断长推理 SSE 流。
// 正确做法是拆分为：DialContext(5s) + 每上游独立的 TTFTTimeout + 帧间静默 ChunkIdleTimeout。
func NewEngine(
	router *WeightedRouter,
	limiter domain.QuotaLimiter,
	billing domain.BillingRecorder,
	metrics *telemetry.Metrics,
	log *slog.Logger,
	cfg EngineConfig,
) *Engine {
	if cfg.DefaultMaxTokens <= 0 {
		cfg.DefaultMaxTokens = 256
	}
	if cfg.ChunkIdleTimeout <= 0 {
		cfg.ChunkIdleTimeout = 15 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     90 * time.Second,
	}

	return &Engine{
		router:  router,
		limiter: limiter,
		billing: billing,
		metrics: metrics,
		log:     log,
		client:  &http.Client{Transport: transport, Timeout: 0},
		cfg:     cfg,
		tracer:  otel.Tracer("aethergate/gateway"),
	}
}

func (e *Engine) Router() *WeightedRouter {
	return e.router
}

// HandleChatCompletions 处理 OpenAI 兼容的 POST /v1/chat/completions（流式 SSE 与非流式 JSON）。
func (e *Engine) HandleChatCompletions(w http.ResponseWriter, r *http.Request, identity domain.AuthIdentity) {
	ctx, span := e.tracer.Start(r.Context(), "gateway.chat_completions",
		trace.WithAttributes(attribute.String("tenant.id", identity.Tenant.ID)))
	defer span.End()

	startTime := time.Now()
	requestID := ensureRequestID(r)
	w.Header().Set("X-Request-ID", requestID)

	// 1. 限制最大请求体（2MB）防超大 Prompt OOM 攻击
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "failed to read request body")
		return
	}

	var req domain.ChatCompletionRequest
	if err := json.Unmarshal(rawBody, &req); err != nil || len(req.Messages) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "messages must be a non-empty array")
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = "gpt-4o-mini"
	}

	// 保留原始 JSON 中的额外扩展字段（如 top_p/tools），并在流式模式下强制注入 include_usage=true
	var rawMap map[string]any
	if err := json.Unmarshal(rawBody, &rawMap); err != nil {
		rawMap = map[string]any{}
	}
	rawMap["model"] = req.Model
	if req.Stream {
		rawMap["stream_options"] = map[string]any{"include_usage": true}
	}

	// 2. 估算 Prompt Token + 预留 Output Token 预算，执行阶段一 RPM + TPM 原子预扣
	estPromptTokens := 0
	for _, m := range req.Messages {
		estPromptTokens += domain.EstimateTokens(m.Content)
	}
	if estPromptTokens == 0 {
		estPromptTokens = 1
	}
	reserveOutput := req.MaxTokens
	if reserveOutput <= 0 {
		reserveOutput = e.cfg.DefaultMaxTokens
	}
	estimatedTotal := estPromptTokens + reserveOutput

	reservation, ok := e.enforceRateLimit(ctx, w, identity.Tenant, estimatedTotal)
	if !ok {
		return
	}

	// 3. 按优先级与权重获取候选上游，执行首字节前透明 Fallback 拨号
	candidates := e.router.Candidates(req.Model)
	if len(candidates) == 0 {
		e.reconcileAsyncSafe(ctx, reservation, 0)
		writeOpenAIError(w, http.StatusServiceUnavailable, "service_unavailable", "no upstream provider configured for model "+req.Model)
		return
	}

	resp, streamCancel, chosen, fallbackUsed, ttftDur, dialErr := e.dialWithFallback(ctx, r, "/v1/chat/completions", candidates, rawMap)
	if dialErr != nil {
		e.reconcileAsyncSafe(ctx, reservation, 0)
		if ctx.Err() != nil {
			// 客户端在拿到任何响应前已主动断开
			return
		}
		var uErr *upstreamError
		if errors.As(dialErr, &uErr) && uErr.StatusCode >= 400 && uErr.StatusCode < 500 && uErr.StatusCode != http.StatusTooManyRequests {
			// 不可降级的 4xx（如 400/401/403）原样透传给调用方
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(uErr.StatusCode)
			if strings.TrimSpace(uErr.Body) != "" {
				_, _ = w.Write([]byte(uErr.Body))
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": uErr.Error(), "type": "upstream_error"}})
			}
			return
		}
		writeOpenAIError(w, http.StatusBadGateway, "upstream_unavailable", "all upstream providers failed: "+dialErr.Error())
		return
	}
	defer streamCancel()
	defer resp.Body.Close()

	e.router.MarkSuccess(chosen.Name)
	span.SetAttributes(
		attribute.String("llm.provider", chosen.Name),
		attribute.String("llm.model", req.Model),
		attribute.Bool("llm.stream", req.Stream),
		attribute.Bool("llm.fallback_used", fallbackUsed),
	)
	if e.metrics != nil {
		e.metrics.LLMTTFTSeconds.WithLabelValues(chosen.Name, req.Model).Observe(ttftDur.Seconds())
	}

	w.Header().Set("X-AetherGate-Provider", chosen.Name)
	w.Header().Set("X-AetherGate-Fallback", strconv.FormatBool(fallbackUsed))
	w.Header().Set("X-AetherGate-TTFT-Ms", strconv.FormatInt(ttftDur.Milliseconds(), 10))

	if req.Stream {
		e.relaySSEStream(ctx, w, resp, streamCancel, relayMeta{
			requestID:       requestID,
			identity:        identity,
			endpoint:        "/v1/chat/completions",
			model:           req.Model,
			provider:        chosen,
			fallbackUsed:    fallbackUsed,
			estPromptTokens: estPromptTokens,
			reservation:     reservation,
			startTime:       startTime,
			ttftDur:         ttftDur,
		})
		return
	}

	// 非流式 JSON 转发路径
	e.relayNonStreamChat(ctx, w, resp, relayMeta{
		requestID:       requestID,
		identity:        identity,
		endpoint:        "/v1/chat/completions",
		model:           req.Model,
		provider:        chosen,
		fallbackUsed:    fallbackUsed,
		estPromptTokens: estPromptTokens,
		reservation:     reservation,
		startTime:       startTime,
		ttftDur:         ttftDur,
	})
}

// HandleEmbeddings 处理 OpenAI 兼容的 POST /v1/embeddings（为阶段 B RAG 引擎提前打通网关层）。
func (e *Engine) HandleEmbeddings(w http.ResponseWriter, r *http.Request, identity domain.AuthIdentity) {
	ctx, span := e.tracer.Start(r.Context(), "gateway.embeddings",
		trace.WithAttributes(attribute.String("tenant.id", identity.Tenant.ID)))
	defer span.End()

	startTime := time.Now()
	requestID := ensureRequestID(r)
	w.Header().Set("X-Request-ID", requestID)

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}

	var rawMap map[string]any
	if err := json.Unmarshal(rawBody, &rawMap); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON body")
		return
	}
	model, _ := rawMap["model"].(string)
	if strings.TrimSpace(model) == "" {
		model = "text-embedding-3-small"
		rawMap["model"] = model
	}

	estTokens := domain.EstimateTokens(string(rawBody))
	reservation, ok := e.enforceRateLimit(ctx, w, identity.Tenant, estTokens)
	if !ok {
		return
	}

	candidates := e.router.Candidates(model)
	if len(candidates) == 0 {
		e.reconcileAsyncSafe(ctx, reservation, 0)
		writeOpenAIError(w, http.StatusServiceUnavailable, "service_unavailable", "no upstream provider configured")
		return
	}

	resp, streamCancel, chosen, fallbackUsed, ttftDur, dialErr := e.dialWithFallback(ctx, r, "/v1/embeddings", candidates, rawMap)
	if dialErr != nil {
		e.reconcileAsyncSafe(ctx, reservation, 0)
		writeOpenAIError(w, http.StatusBadGateway, "upstream_unavailable", "all upstream providers failed: "+dialErr.Error())
		return
	}
	defer streamCancel()
	defer resp.Body.Close()
	e.router.MarkSuccess(chosen.Name)

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		e.reconcileAsyncSafe(ctx, reservation, 0)
		writeOpenAIError(w, http.StatusBadGateway, "upstream_read_error", "failed reading embedding response")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AetherGate-Provider", chosen.Name)
	w.Header().Set("X-AetherGate-Fallback", strconv.FormatBool(fallbackUsed))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)

	var embResp domain.EmbeddingResponse
	promptTokens := estTokens
	estimated := true
	if json.Unmarshal(respBytes, &embResp) == nil && embResp.Usage.TotalTokens > 0 {
		promptTokens = embResp.Usage.PromptTokens
		if promptTokens == 0 {
			promptTokens = embResp.Usage.TotalTokens
		}
		estimated = false
	}

	e.reconcileAsyncSafe(ctx, reservation, promptTokens)
	e.recordBilling(domain.UsageRecord{
		RequestID:      requestID,
		TenantID:       identity.Tenant.ID,
		APIKeyID:       identity.APIKey.ID,
		Endpoint:       "/v1/embeddings",
		Model:          model,
		Provider:       chosen.Name,
		PromptTokens:   promptTokens,
		TotalTokens:    promptTokens,
		CostMicroUSD:   domain.CalculateCostMicroUSD(promptTokens, 0, chosen.InputPriceMicroPer1M, 0),
		TTFTMs:         ttftDur.Milliseconds(),
		LatencyMs:      time.Since(startTime).Milliseconds(),
		StatusCode:     http.StatusOK,
		IsStream:       false,
		Estimated:      estimated,
		FallbackUsed:   fallbackUsed,
		CreatedAt:      time.Now().UTC(),
	})
}

type relayMeta struct {
	requestID       string
	identity        domain.AuthIdentity
	endpoint        string
	model           string
	provider        domain.ProviderConfig
	fallbackUsed    bool
	estPromptTokens int
	reservation     domain.QuotaReservation
	startTime       time.Time
	ttftDur         time.Duration
}

func (e *Engine) relaySSEStream(
	parentCtx context.Context,
	w http.ResponseWriter,
	resp *http.Response,
	streamCancel context.CancelFunc,
	meta relayMeta,
) {
	if e.metrics != nil {
		e.metrics.ActiveStreams.Inc()
		defer e.metrics.ActiveStreams.Dec()
	}

	// 1. SSE 生产级 4 大必备响应头（X-Accel-Buffering: no 防止 Nginx 攒满缓冲才下发！）
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// 2. 使用 Go 1.20+ http.NewResponseController 穿透包装链 Flush，并解除全局固定 WriteTimeout
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.Flush()

	// 3. 帧间静默超时：只要上游在正常吐字，每帧重置计时器；若中途假死超过 ChunkIdleTimeout，主动取消上游
	//    使用 atomic.Bool 避免 time.AfterFunc 后台协程与主协程之间产生 Data Race！
	var idleTimedOut atomic.Bool
	idleTimer := time.AfterFunc(e.cfg.ChunkIdleTimeout, func() {
		idleTimedOut.Store(true)
		streamCancel()
	})
	defer idleTimer.Stop()

	// 4. 使用 bufio.Reader.ReadBytes('\n') 而非 bufio.Scanner，彻底杜绝单行 >64KB 截断崩流！
	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	var (
		finalUsage      *domain.Usage
		streamedContent strings.Builder
		clientCanceled  bool
		firstByteSent   bool
	)

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			idleTimer.Reset(e.cfg.ChunkIdleTimeout)

			// 旁路解析 SSE data 帧：采集精确 usage 或累积已吐出文本用于断连防白嫖估算
			trimmed := bytes.TrimSpace(line)
			if bytes.HasPrefix(trimmed, []byte("data:")) {
				payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
				if len(payload) > 0 && !bytes.Equal(payload, []byte("[DONE]")) {
					var chunk domain.ChatCompletionChunk
					if json.Unmarshal(payload, &chunk) == nil {
						if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
							streamedContent.WriteString(chunk.Choices[0].Delta.Content)
						}
						if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
							u := *chunk.Usage
							finalUsage = &u
						}
					}
				}
			}

			// 单帧动态写超时：既允许 5 分钟长流正常吐字，又能踢掉彻底僵死的慢客户端；
			// 写完当前帧后立即清除写超时，避免等待上游下一帧期间误触过期导致错误帧无法下发！
			_ = rc.SetWriteDeadline(time.Now().Add(e.cfg.ChunkIdleTimeout))
			if _, wErr := w.Write(line); wErr != nil {
				clientCanceled = true
				streamCancel()
				break
			}
			if fErr := rc.Flush(); fErr != nil {
				clientCanceled = true
				streamCancel()
				break
			}
			_ = rc.SetWriteDeadline(time.Time{})
			firstByteSent = true
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) && !idleTimedOut.Load() {
				break
			}
			if parentCtx.Err() != nil {
				// 客户端主动关闭连接：streamCtx 已随 parentCtx 取消，上游推理立即止损！
				clientCanceled = true
				break
			}
			// 首字节已发出后上游异常断开或帧间超时：绝对不能透明重启另一个上游，只能下发结构化错误帧收敛
			if firstByteSent {
				errMsg := "upstream stream error"
				if idleTimedOut.Load() {
					errMsg = "upstream chunk idle timeout"
				}
				_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_, _ = fmt.Fprintf(w, "data: {\"error\":{\"message\":%q,\"type\":\"stream_error\"}}\n\n", errMsg)
				_ = rc.Flush()
			}
			break
		}
	}

	if parentCtx.Err() != nil {
		clientCanceled = true
	}

	// 5. 计算真实/兜底 Token（防客户端倒数第二帧断连白嫖）
	promptTokens := meta.estPromptTokens
	completionTokens := 0
	estimated := false
	if finalUsage != nil {
		promptTokens = finalUsage.PromptTokens
		completionTokens = finalUsage.CompletionTokens
	} else {
		estimated = true
		completionTokens = domain.EstimateTokens(streamedContent.String())
	}
	totalTokens := promptTokens + completionTokens

	if clientCanceled && e.metrics != nil {
		e.metrics.LLMClientCancels.WithLabelValues(meta.identity.Tenant.ID, meta.provider.Name).Inc()
	}

	// 6. 致命细节防踩坑：流结束后必须用脱离取消信号的独立 Context 回补 Redis TPM，绝不复用已取消的 parentCtx！
	e.reconcileAsyncSafe(parentCtx, meta.reservation, totalTokens)

	// 7. 整数 MicroUSD 计费并异步非阻塞入账
	costMicro := domain.CalculateCostMicroUSD(
		promptTokens,
		completionTokens,
		meta.provider.InputPriceMicroPer1M,
		meta.provider.OutputPriceMicroPer1M,
	)
	e.recordBilling(domain.UsageRecord{
		RequestID:        meta.requestID,
		TenantID:         meta.identity.Tenant.ID,
		APIKeyID:         meta.identity.APIKey.ID,
		Endpoint:         meta.endpoint,
		Model:            meta.model,
		Provider:         meta.provider.Name,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      totalTokens,
		CostMicroUSD:     costMicro,
		TTFTMs:           meta.ttftDur.Milliseconds(),
		LatencyMs:        time.Since(meta.startTime).Milliseconds(),
		StatusCode:       http.StatusOK,
		IsStream:         true,
		Estimated:        estimated,
		ClientCanceled:   clientCanceled,
		FallbackUsed:     meta.fallbackUsed,
		CreatedAt:        time.Now().UTC(),
	})
}

func (e *Engine) relayNonStreamChat(parentCtx context.Context, w http.ResponseWriter, resp *http.Response, meta relayMeta) {
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		e.reconcileAsyncSafe(parentCtx, meta.reservation, 0)
		writeOpenAIError(w, http.StatusBadGateway, "upstream_read_error", "failed reading upstream response")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(bodyBytes)

	var parsed domain.ChatCompletionResponse
	promptTokens := meta.estPromptTokens
	completionTokens := 0
	estimated := true
	if json.Unmarshal(bodyBytes, &parsed) == nil {
		if parsed.Usage != nil && parsed.Usage.TotalTokens > 0 {
			promptTokens = parsed.Usage.PromptTokens
			completionTokens = parsed.Usage.CompletionTokens
			estimated = false
		} else if len(parsed.Choices) > 0 {
			completionTokens = domain.EstimateTokens(parsed.Choices[0].Message.Content)
		}
	}
	totalTokens := promptTokens + completionTokens

	e.reconcileAsyncSafe(parentCtx, meta.reservation, totalTokens)
	costMicro := domain.CalculateCostMicroUSD(
		promptTokens,
		completionTokens,
		meta.provider.InputPriceMicroPer1M,
		meta.provider.OutputPriceMicroPer1M,
	)
	e.recordBilling(domain.UsageRecord{
		RequestID:        meta.requestID,
		TenantID:         meta.identity.Tenant.ID,
		APIKeyID:         meta.identity.APIKey.ID,
		Endpoint:         meta.endpoint,
		Model:            meta.model,
		Provider:         meta.provider.Name,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      totalTokens,
		CostMicroUSD:     costMicro,
		TTFTMs:           meta.ttftDur.Milliseconds(),
		LatencyMs:        time.Since(meta.startTime).Milliseconds(),
		StatusCode:       http.StatusOK,
		IsStream:         false,
		Estimated:        estimated,
		FallbackUsed:     meta.fallbackUsed,
		CreatedAt:        time.Now().UTC(),
	})
}

func (e *Engine) dialWithFallback(
	parentCtx context.Context,
	origReq *http.Request,
	endpointPath string,
	candidates []domain.ProviderConfig,
	rawMap map[string]any,
) (*http.Response, context.CancelFunc, domain.ProviderConfig, bool, time.Duration, error) {
	var lastErr error
	var failedProvider string
	var failedReason string

	for idx, p := range candidates {
		// 若客户端已取消，严禁继续尝试备胎，且不能误伤上游健康状态
		if parentCtx.Err() != nil {
			return nil, nil, domain.ProviderConfig{}, false, 0, parentCtx.Err()
		}

		payload, err := buildProviderPayload(rawMap, p.ModelOverride)
		if err != nil {
			return nil, nil, domain.ProviderConfig{}, false, 0, err
		}

		attemptStart := time.Now()
		resp, cancel, uErr := e.dialSingleProvider(parentCtx, origReq, endpointPath, p, payload)
		if uErr == nil {
			fallbackUsed := idx > 0
			if fallbackUsed && e.metrics != nil {
				e.metrics.LLMFallbacksTotal.WithLabelValues(failedProvider, p.Name, failedReason).Inc()
			}
			return resp, cancel, p, fallbackUsed, time.Since(attemptStart), nil
		}

		lastErr = uErr
		// 若错误由客户端自己断开导致，不标记上游故障也不 Fallback
		if parentCtx.Err() != nil {
			return nil, nil, domain.ProviderConfig{}, false, 0, parentCtx.Err()
		}

		if !uErr.isRetryable() {
			// 400 / 401 / 403 / 404 等请求级错误严禁 Fallback！
			return nil, nil, p, false, 0, uErr
		}

		// 429 / 5xx / 网络 / TTFT 超时：标记当前上游进入冷却期，并记录降级日志继续尝试下一候选
		failedProvider = p.Name
		failedReason = uErr.reasonTag()
		e.router.MarkFailure(p.Name, failedReason)
		e.log.Warn("upstream failed before first byte, attempting fallback",
			"failed_provider", p.Name,
			"reason", failedReason,
			"status", uErr.StatusCode,
			"attempt_index", idx,
		)
	}

	return nil, nil, domain.ProviderConfig{}, false, 0, lastErr
}

func (e *Engine) dialSingleProvider(
	parentCtx context.Context,
	origReq *http.Request,
	endpointPath string,
	p domain.ProviderConfig,
	payload []byte,
) (*http.Response, context.CancelFunc, *upstreamError) {
	// 从客户端 r.Context() 派生 streamCtx：浏览器/客户端一断连，上游 HTTP 连接瞬间取消！
	streamCtx, streamCancel := context.WithCancel(parentCtx)

	url := strings.TrimRight(p.BaseURL, "/") + endpointPath
	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		streamCancel()
		return nil, nil, &upstreamError{Provider: p.Name, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	// 仅透传用于实验演练的 X-Mock-* 诊断头，严禁透传客户端原始 Authorization Key 到上游！
	for k, vals := range origReq.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-mock-") {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
	}

	// 只给等待响应头（TTFT）设定时器，响应头一到达立刻 Stop()，不影响后续长流传输！
	ttftTimer := time.AfterFunc(p.TTFTTimeout, streamCancel)
	resp, err := e.client.Do(req)
	ttftTimer.Stop()

	if err != nil {
		streamCancel()
		return nil, nil, &upstreamError{Provider: p.Name, Err: err}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		streamCancel()
		return nil, nil, &upstreamError{
			Provider:   p.Name,
			StatusCode: resp.StatusCode,
			Body:       string(errBody),
		}
	}
	return resp, streamCancel, nil
}

func (e *Engine) enforceRateLimit(
	ctx context.Context,
	w http.ResponseWriter,
	tenant domain.Tenant,
	estimatedTokens int,
) (domain.QuotaReservation, bool) {
	if e.limiter == nil {
		return domain.QuotaReservation{}, true
	}
	policy := domain.QuotaPolicy{RPM: tenant.RPMLimit, TPM: tenant.TPMLimit}
	dec, err := e.limiter.Reserve(ctx, tenant.ID, estimatedTokens, policy)
	if err != nil {
		// 限流依赖故障时明确记录告警并 Fail-Open 或可配置 Fail-Closed；此处记录日志并报错保护账单
		e.log.Error("rate limiter reserve error", "tenant_id", tenant.ID, "err", err)
		writeOpenAIError(w, http.StatusServiceUnavailable, "rate_limiter_unavailable", "quota service temporarily unavailable")
		return domain.QuotaReservation{}, false
	}

	w.Header().Set("X-RateLimit-Remaining-Requests", strconv.Itoa(dec.RemainingRPM))
	w.Header().Set("X-RateLimit-Remaining-Tokens", strconv.Itoa(dec.RemainingTPM))

	if !dec.Allowed {
		if e.metrics != nil {
			e.metrics.RateLimitRejects.WithLabelValues(tenant.ID, dec.Reason).Inc()
		}
		w.Header().Set("Retry-After", strconv.Itoa(dec.RetryAfterSec))
		writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_exceeded",
			fmt.Sprintf("tenant %s quota exceeded (%s); retry after %ds", tenant.ID, dec.Reason, dec.RetryAfterSec))
		return domain.QuotaReservation{}, false
	}
	return dec.Reservation, true
}

func (e *Engine) reconcileAsyncSafe(parentCtx context.Context, res domain.QuotaReservation, actualTokens int) {
	if e.limiter == nil || res.TenantID == "" {
		return
	}
	// 使用 context.WithoutCancel 保留 TraceSpan 同时剥离客户端取消信号，并赋予 2 秒独立收尾超时！
	recCtx, cancel := context.WithTimeout(context.WithoutCancel(parentCtx), 2*time.Second)
	defer cancel()
	if err := e.limiter.Reconcile(recCtx, res, actualTokens); err != nil {
		e.log.Warn("failed to reconcile TPM quota", "tenant_id", res.TenantID, "err", err)
	}
}

func (e *Engine) recordBilling(rec domain.UsageRecord) {
	if e.metrics != nil {
		if rec.PromptTokens > 0 {
			e.metrics.LLMTokensTotal.WithLabelValues(rec.TenantID, rec.Model, rec.Provider, "prompt").Add(float64(rec.PromptTokens))
		}
		if rec.CompletionTokens > 0 {
			e.metrics.LLMTokensTotal.WithLabelValues(rec.TenantID, rec.Model, rec.Provider, "completion").Add(float64(rec.CompletionTokens))
		}
		if rec.CostMicroUSD > 0 {
			e.metrics.LLMCostMicroUSD.WithLabelValues(rec.TenantID, rec.Model, rec.Provider).Add(float64(rec.CostMicroUSD))
		}
	}
	if e.billing != nil {
		e.billing.Enqueue(rec)
	}
}

func buildProviderPayload(orig map[string]any, modelOverride string) ([]byte, error) {
	if modelOverride == "" {
		return json.Marshal(orig)
	}
	cp := make(map[string]any, len(orig))
	for k, v := range orig {
		cp[k] = v
	}
	cp["model"] = modelOverride
	return json.Marshal(cp)
}

func ensureRequestID(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Request-ID")); id != "" {
		return id
	}
	return "req-" + uuid.NewString()
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
			"code":    status,
		},
	})
}
