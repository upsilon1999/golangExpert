package mockllm

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

// FaultConfig 控制 MockLLM 的全局故障注入参数（可通过 POST /mock/config 动态调整，无需重启）。
type FaultConfig struct {
	PrimaryFailStatus int `json:"primary_fail_status"` // 例如 429 / 500 / 503，0 表示健康
	BackupFailStatus  int `json:"backup_fail_status"`
	PrimaryTTFTMs     int `json:"primary_ttft_ms"`     // 首字响应头人为延迟（毫秒）
	BackupTTFTMs      int `json:"backup_ttft_ms"`
	ChunkDelayMs      int `json:"chunk_delay_ms"`      // 流式吐字帧间延迟（毫秒），默认 40ms
	EmbeddingDim      int `json:"embedding_dim"`       // 向量维度，默认 384（与 M3-T4 pgvector 无缝衔接）
}

// ChannelStats 记录单条模拟通道的实时观测计数，用于验证 Fallback 切换与客户端断连止损。
type ChannelStats struct {
	ChatRequests      int64 `json:"chat_requests"`
	EmbeddingRequests int64 `json:"embedding_requests"`
	FailedInjections  int64 `json:"failed_injections"`
	ChunksSent        int64 `json:"chunks_sent"`
	CanceledMidstream int64 `json:"canceled_midstream"`
}

// StatsSnapshot 是 GET /mock/stats 返回的全景统计快照。
type StatsSnapshot struct {
	Primary ChannelStats `json:"primary"`
	Backup  ChannelStats `json:"backup"`
	Default ChannelStats `json:"default"`
	Config  FaultConfig  `json:"config"`
}

type channelCounters struct {
	chatReqs      atomic.Int64
	embedReqs     atomic.Int64
	failInjects   atomic.Int64
	chunksSent    atomic.Int64
	canceledMid   atomic.Int64
}

func (c *channelCounters) snapshot() ChannelStats {
	return ChannelStats{
		ChatRequests:      c.chatReqs.Load(),
		EmbeddingRequests: c.embedReqs.Load(),
		FailedInjections:  c.failInjects.Load(),
		ChunksSent:        c.chunksSent.Load(),
		CanceledMidstream: c.canceledMid.Load(),
	}
}

func (c *channelCounters) reset() {
	c.chatReqs.Store(0)
	c.embedReqs.Store(0)
	c.failInjects.Store(0)
	c.chunksSent.Store(0)
	c.canceledMid.Store(0)
}

// Server 实现兼容 OpenAI 协议的内置 Mock LLM & Embedding 服务器。
// 单个进程同时提供 /primary/v1/* 与 /backup/v1/* 两条独立通道，
// 方便零基础学员只启动一个 :8084 进程即可完整体验主备路由与故障降级！
type Server struct {
	mu  sync.RWMutex
	cfg FaultConfig

	primaryStats channelCounters
	backupStats  channelCounters
	defaultStats channelCounters
	seq          atomic.Int64
}

// NewServer 创建默认配置健康的 Mock LLM Server。
func NewServer() *Server {
	return &Server{
		cfg: FaultConfig{
			ChunkDelayMs: 40,
			EmbeddingDim: 384,
		},
	}
}

func (s *Server) SetConfig(cfg FaultConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg.ChunkDelayMs < 0 {
		cfg.ChunkDelayMs = 0
	}
	if cfg.EmbeddingDim <= 0 {
		cfg.EmbeddingDim = 384
	}
	s.cfg = cfg
}

func (s *Server) GetConfig() FaultConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Server) Stats() StatsSnapshot {
	return StatsSnapshot{
		Primary: s.primaryStats.snapshot(),
		Backup:  s.backupStats.snapshot(),
		Default: s.defaultStats.snapshot(),
		Config:  s.GetConfig(),
	}
}

func (s *Server) Reset() {
	s.SetConfig(FaultConfig{ChunkDelayMs: 40, EmbeddingDim: 384})
	s.primaryStats.reset()
	s.backupStats.reset()
	s.defaultStats.reset()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	switch {
	case path == "/healthz" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "aethergate-mockllm"})
		return
	case path == "/mock/stats" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.Stats())
		return
	case path == "/mock/config" && r.Method == http.MethodPost:
		var cfg FaultConfig
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&cfg); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid mock config JSON")
			return
		}
		s.SetConfig(cfg)
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "config": s.GetConfig()})
		return
	case path == "/mock/reset" && r.Method == http.MethodPost:
		s.Reset()
		writeJSON(w, http.StatusOK, map[string]any{"status": "reset", "stats": s.Stats()})
		return
	}

	channel := "default"
	subPath := path
	switch {
	case strings.HasPrefix(path, "/primary/"):
		channel = "primary"
		subPath = strings.TrimPrefix(path, "/primary")
	case strings.HasPrefix(path, "/backup/"):
		channel = "backup"
		subPath = strings.TrimPrefix(path, "/backup")
	}

	switch {
	case subPath == "/v1/models" && r.Method == http.MethodGet:
		s.handleModels(w, channel)
	case subPath == "/v1/chat/completions" && r.Method == http.MethodPost:
		s.handleChatCompletions(w, r, channel)
	case subPath == "/v1/embeddings" && r.Method == http.MethodPost:
		s.handleEmbeddings(w, r, channel)
	default:
		writeOpenAIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown mockllm path: %s", path))
	}
}

func (s *Server) countersFor(channel string) *channelCounters {
	switch channel {
	case "primary":
		return &s.primaryStats
	case "backup":
		return &s.backupStats
	default:
		return &s.defaultStats
	}
}

func (s *Server) handleModels(w http.ResponseWriter, channel string) {
	now := time.Now().Unix()
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []map[string]any{
			{"id": "gpt-4o-mini", "object": "model", "created": now, "owned_by": "mockllm-" + channel},
			{"id": "deepseek-chat", "object": "model", "created": now, "owned_by": "mockllm-" + channel},
			{"id": "text-embedding-3-small", "object": "model", "created": now, "owned_by": "mockllm-" + channel},
		},
	})
}

func (s *Server) resolveFaultAndDelays(r *http.Request, channel string) (failStatus int, ttftDelay, chunkDelay time.Duration) {
	cfg := s.GetConfig()
	chunkDelay = time.Duration(cfg.ChunkDelayMs) * time.Millisecond

	switch channel {
	case "primary":
		failStatus = cfg.PrimaryFailStatus
		ttftDelay = time.Duration(cfg.PrimaryTTFTMs) * time.Millisecond
	case "backup":
		failStatus = cfg.BackupFailStatus
		ttftDelay = time.Duration(cfg.BackupTTFTMs) * time.Millisecond
	}

	// 请求头覆盖（方便单次测试脚本精确注入故障，互不污染其他并发请求）
	if v := parseIntHeader(r, "X-Mock-Fail-Status"); v > 0 {
		failStatus = v
	}
	if channel == "primary" {
		if v := parseIntHeader(r, "X-Mock-Primary-Fail"); v > 0 {
			failStatus = v
		}
		if v := parseIntHeader(r, "X-Mock-Primary-TTFT-Ms"); v > 0 {
			ttftDelay = time.Duration(v) * time.Millisecond
		}
	}
	if channel == "backup" {
		if v := parseIntHeader(r, "X-Mock-Backup-Fail"); v > 0 {
			failStatus = v
		}
	}
	if v := parseIntHeader(r, "X-Mock-TTFT-Ms"); v > 0 {
		ttftDelay = time.Duration(v) * time.Millisecond
	}
	if v := parseIntHeader(r, "X-Mock-Delay-Ms"); v > 0 {
		ttftDelay = time.Duration(v) * time.Millisecond
	}
	if r.Header.Get("X-Mock-Chunk-Delay-Ms") != "" {
		if v, err := strconv.Atoi(r.Header.Get("X-Mock-Chunk-Delay-Ms")); err == nil && v >= 0 {
			chunkDelay = time.Duration(v) * time.Millisecond
		}
	}
	return failStatus, ttftDelay, chunkDelay
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request, channel string) {
	stats := s.countersFor(channel)
	stats.chatReqs.Add(1)

	var req domain.ChatCompletionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil || len(req.Messages) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "messages is required and must be valid JSON")
		return
	}
	if req.Model == "" {
		req.Model = "gpt-4o-mini"
	}

	failStatus, ttftDelay, chunkDelay := s.resolveFaultAndDelays(r, channel)

	// 模拟首字延迟（TTFT）：期间严格监听 r.Context().Done()，若网关 TTFT 超时取消则立刻退出！
	if ttftDelay > 0 {
		timer := time.NewTimer(ttftDelay)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	// 故障注入：模拟上游 429 / 500 / 503 / 400 等响应
	if failStatus >= 400 {
		stats.failInjects.Add(1)
		if failStatus == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "2")
		}
		writeOpenAIError(w, failStatus, "mock_injected_error",
			fmt.Sprintf("mockllm[%s] injected HTTP %d error", channel, failStatus))
		return
	}

	promptTokens := 0
	lastUserPrompt := ""
	for _, m := range req.Messages {
		promptTokens += domain.EstimateTokens(m.Content)
		for _, tc := range m.ToolCalls {
			promptTokens += domain.EstimateTokens(tc.Function.Name + tc.Function.Arguments)
		}
		if m.Role == "user" {
			lastUserPrompt = m.Content
		}
	}
	if promptTokens == 0 {
		promptTokens = 4
	}

	chatID := fmt.Sprintf("chatcmpl-mock-%s-%d", channel, s.seq.Add(1))
	created := time.Now().Unix()

	// 若请求携带了 OpenAI Tools 定义（Agent ReAct 工具调用模式），走确定性 Tool Calling 模拟器：
	// 零外部付费 API Key 即可完整验证“模型意图 → Go 工具安检执行 → Observation 回传 → 溯源回答”全闭环！
	if len(req.Tools) > 0 && !req.Stream {
		msg, finishReason := s.simulateToolCallingTurn(r, channel, req, lastUserPrompt)
		compText := msg.Content
		for _, tc := range msg.ToolCalls {
			compText += tc.Function.Name + tc.Function.Arguments
		}
		completionTokens := domain.EstimateTokens(compText)
		if completionTokens < 8 {
			completionTokens = 8
		}
		writeJSON(w, http.StatusOK, domain.ChatCompletionResponse{
			ID:      chatID,
			Object:  "chat.completion",
			Created: created,
			Model:   req.Model,
			Choices: []domain.ChatCompletionChoice{
				{
					Index:        0,
					Message:      msg,
					FinishReason: finishReason,
				},
			},
			Usage: &domain.Usage{
				PromptTokens:     promptTokens,
				CompletionTokens: completionTokens,
				TotalTokens:      promptTokens + completionTokens,
			},
		})
		return
	}

	chunks := buildMockReplyChunks(channel, req.Model, lastUserPrompt, parseIntHeader(r, "X-Mock-Chunk-Count"), parseIntHeader(r, "X-Mock-Chunk-Bytes"))
	fullReply := strings.Join(chunks, "")
	completionTokens := domain.EstimateTokens(fullReply)
	if req.MaxTokens > 0 && completionTokens > req.MaxTokens {
		completionTokens = req.MaxTokens
	}

	if !req.Stream {
		writeJSON(w, http.StatusOK, domain.ChatCompletionResponse{
			ID:      chatID,
			Object:  "chat.completion",
			Created: created,
			Model:   req.Model,
			Choices: []domain.ChatCompletionChoice{
				{
					Index:        0,
					Message:      domain.ChatMessage{Role: "assistant", Content: fullReply},
					FinishReason: "stop",
				},
			},
			Usage: &domain.Usage{
				PromptTokens:     promptTokens,
				CompletionTokens: completionTokens,
				TotalTokens:      promptTokens + completionTokens,
			},
		})
		return
	}

	// 流式 SSE 响应
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	failMidstreamAfter := parseIntHeader(r, "X-Mock-Fail-Midstream")
	includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage

	for i, piece := range chunks {
		// 严格监听客户端/网关断连信号：一旦取消，立刻停止生成后续 Chunk 并计数！
		select {
		case <-r.Context().Done():
			stats.canceledMid.Add(1)
			return
		default:
		}

		if failMidstreamAfter > 0 && i == failMidstreamAfter {
			// 模拟“首字节已发出后上游中途异常断流”场景
			_, _ = fmt.Fprintf(w, "data: {\"error\":{\"message\":\"upstream stream interrupted mid-generation\",\"type\":\"server_error\"}}\n\n")
			_ = rc.Flush()
			return
		}

		delta := domain.ChatStreamDelta{Content: piece}
		if i == 0 {
			delta.Role = "assistant"
		}
		frame := domain.ChatCompletionChunk{
			ID:      chatID,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   req.Model,
			Choices: []domain.ChatStreamChoice{
				{Index: 0, Delta: delta},
			},
		}
		raw, _ := json.Marshal(frame)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			stats.canceledMid.Add(1)
			return
		}
		_ = rc.Flush()
		stats.chunksSent.Add(1)

		if chunkDelay > 0 && i < len(chunks)-1 {
			timer := time.NewTimer(chunkDelay)
			select {
			case <-r.Context().Done():
				timer.Stop()
				stats.canceledMid.Add(1)
				return
			case <-timer.C:
			}
		}
	}

	stopReason := "stop"
	finalChunk := domain.ChatCompletionChunk{
		ID:      chatID,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   req.Model,
		Choices: []domain.ChatStreamChoice{
			{Index: 0, Delta: domain.ChatStreamDelta{}, FinishReason: &stopReason},
		},
	}
	if includeUsage {
		finalChunk.Usage = &domain.Usage{
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      promptTokens + completionTokens,
		}
	}
	rawFinal, _ := json.Marshal(finalChunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", rawFinal)
	_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	_ = rc.Flush()
}

type rawEmbeddingRequest struct {
	Model      string          `json:"model"`
	Input      json.RawMessage `json:"input"`
	Dimensions int             `json:"dimensions,omitempty"`
}

func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request, channel string) {
	stats := s.countersFor(channel)
	stats.embedReqs.Add(1)

	var req rawEmbeddingRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil || len(req.Input) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "input is required")
		return
	}
	if req.Model == "" {
		req.Model = "text-embedding-3-small"
	}

	failStatus, ttftDelay, _ := s.resolveFaultAndDelays(r, channel)
	if ttftDelay > 0 {
		timer := time.NewTimer(ttftDelay)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if failStatus >= 400 {
		stats.failInjects.Add(1)
		writeOpenAIError(w, failStatus, "mock_injected_error",
			fmt.Sprintf("mockllm[%s] injected HTTP %d on embeddings", channel, failStatus))
		return
	}

	inputs, err := parseEmbeddingInputs(req.Input)
	if err != nil || len(inputs) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "input must be a string or array of strings")
		return
	}

	dim := req.Dimensions
	if dim <= 0 {
		dim = s.GetConfig().EmbeddingDim
	}
	if dim > 2048 {
		dim = 2048
	}

	data := make([]domain.EmbeddingData, 0, len(inputs))
	totalTokens := 0
	for idx, text := range inputs {
		totalTokens += domain.EstimateTokens(text)
		data = append(data, domain.EmbeddingData{
			Object:    "embedding",
			Index:     idx,
			Embedding: deterministicEmbedding(text, dim),
		})
	}

	writeJSON(w, http.StatusOK, domain.EmbeddingResponse{
		Object: "list",
		Data:   data,
		Model:  req.Model,
		Usage: domain.Usage{
			PromptTokens: totalTokens,
			TotalTokens:  totalTokens,
		},
	})
}

func parseEmbeddingInputs(raw json.RawMessage) ([]string, error) {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return many, nil
	}
	return nil, fmt.Errorf("unsupported input format")
}

// deterministicEmbedding 生成确定性 L2 归一化向量（同词/相似词元具备高余弦相似度，
// 零 API Key 即可为后续 M3-T4 RAG 混合检索提供稳定可复现的语义向量！）。
func deterministicEmbedding(text string, dim int) []float32 {
	vec := make([]float32, dim)
	normalized := strings.ToLower(strings.TrimSpace(text))
	if normalized == "" {
		vec[0] = 1
		return vec
	}

	// 混合词级与双字符 n-gram（兼顾中英文语义重叠度）
	runes := []rune(normalized)
	for i := 0; i < len(runes); i++ {
		h := fnv.New32a()
		_, _ = h.Write([]byte(string(runes[i])))
		idx := int(h.Sum32()) % dim
		vec[idx] += 1.0

		if i+1 < len(runes) {
			h2 := fnv.New32a()
			_, _ = h2.Write([]byte(string(runes[i : i+2])))
			idx2 := int(h2.Sum32()) % dim
			vec[idx2] += 1.5
		}
	}

	var normSq float64
	for _, v := range vec {
		normSq += float64(v) * float64(v)
	}
	if normSq == 0 {
		vec[0] = 1
		return vec
	}
	invNorm := float32(1.0 / math.Sqrt(normSq))
	for i := range vec {
		vec[i] *= invNorm
	}
	return vec
}

func buildMockReplyChunks(channel, model, prompt string, customCount, customChunkBytes int) []string {
	if customChunkBytes > 0 {
		n := customCount
		if n <= 0 {
			n = 2
		}
		payload := strings.Repeat("A", customChunkBytes)
		out := make([]string, n)
		for i := range out {
			out[i] = payload
		}
		return out
	}

	if customCount > 0 {
		out := make([]string, customCount)
		for i := 0; i < customCount; i++ {
			out[i] = fmt.Sprintf("[%s#%d] ", channel, i+1)
		}
		return out
	}

	shortPrompt := prompt
	if len([]rune(shortPrompt)) > 36 {
		shortPrompt = string([]rune(shortPrompt)[:36]) + "..."
	}

	return []string{
		fmt.Sprintf("[AetherGate Mock:%s/%s] ", channel, model),
		"已收到你的请求：",
		fmt.Sprintf("“%s”。", shortPrompt),
		"当前正在通过 SSE（Server-Sent Events）",
		"以零缓冲流式模式逐帧返回：",
		"1) 客户端断连将通过 r.Context() 立即止损上游推理；",
		"2) 若主通道触发 429/5xx 或 TTFT 超时，",
		"网关会在首字节前透明切换至备用通道；",
		"3) 流结束后异步回补 Redis TPM 配额并幂等写入 MicroUSD 账本。",
	}
}

func parseIntHeader(r *http.Request, name string) int {
	v := strings.TrimSpace(r.Header.Get(name))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    status,
		},
	})
}

// simulateToolCallingTurn 模拟遵循 OpenAI Function/Tool Calling 协议的 ReAct 智能体大脑：
//   - 若 Prompt 包含 [MOCK_FORCE_LOOP] 或请求头 X-Mock-Force-Loop=true，则持续输出相同工具调用以测试死循环熔断；
//   - 第 1 步优先调用 search_knowledge_base 检索租户知识库；
//   - 若用户目标包含算术表达式 / 费用计算，进一步调用 calculator；
//   - 若用户目标要求查询用量/账单，调用 get_tenant_usage；
//   - 若用户目标要求创建工单，调用 create_support_ticket；
//   - 拿到所有所需工具的 Observation 后，综合工具返回内容生成带出处引用的最终回复。
func (s *Server) simulateToolCallingTurn(
	r *http.Request,
	channel string,
	req domain.ChatCompletionRequest,
	userGoal string,
) (domain.ChatMessage, string) {
	available := make(map[string]bool, len(req.Tools))
	for _, t := range req.Tools {
		available[t.Function.Name] = true
	}

	calledTools := make(map[string]int)
	var observations []struct {
		ToolName string
		Content  string
	}
	callNameByID := make(map[string]string)

	for _, m := range req.Messages {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				calledTools[tc.Function.Name]++
				callNameByID[tc.ID] = tc.Function.Name
			}
		}
		if m.Role == "tool" {
			name := m.Name
			if name == "" {
				name = callNameByID[m.ToolCallID]
			}
			observations = append(observations, struct {
				ToolName string
				Content  string
			}{ToolName: name, Content: m.Content})
		}
	}

	lowerGoal := strings.ToLower(userGoal)
	seqID := s.seq.Add(1)

	// 场景 A：刻意构造重复调用，专用于自动化验证 Agent 的“连续相同工具调用死循环熔断”
	if strings.Contains(userGoal, "[MOCK_FORCE_LOOP]") || strings.EqualFold(r.Header.Get("X-Mock-Force-Loop"), "true") {
		if available["search_knowledge_base"] {
			argsJSON, _ := json.Marshal(map[string]any{
				"query": "loop_probe_constant_query",
				"top_k": 2,
			})
			return domain.ChatMessage{
				Role:    "assistant",
				Content: "再次尝试使用相同参数检索知识库（模拟失控死循环）。",
				ToolCalls: []domain.ToolCall{
					{
						ID:   fmt.Sprintf("call_loop_%d", seqID),
						Type: "function",
						Function: domain.ToolCallFunction{
							Name:      "search_knowledge_base",
							Arguments: string(argsJSON),
						},
					},
				},
			}, "tool_calls"
		}
	}

	// 场景 B：第一步检索企业知识库（除纯算术题外默认查知识库）
	needKB := available["search_knowledge_base"] && !strings.Contains(userGoal, "[NO_KB]")
	if needKB && calledTools["search_knowledge_base"] == 0 {
		argsJSON, _ := json.Marshal(map[string]any{
			"query": userGoal,
			"top_k": 3,
		})
		return domain.ChatMessage{
			Role:    "assistant",
			Content: "先调用企业级 RAG 混合检索引擎，从当前租户知识库中召回权威文档片段。",
			ToolCalls: []domain.ToolCall{
				{
					ID:   fmt.Sprintf("call_kb_%d", seqID),
					Type: "function",
					Function: domain.ToolCallFunction{
						Name:      "search_knowledge_base",
						Arguments: string(argsJSON),
					},
				},
			},
		}, "tool_calls"
	}

	// 场景 C：如果目标包含算术表达式或计算意图，调用 calculator 工具
	if available["calculator"] && calledTools["calculator"] == 0 {
		if expr := extractArithmeticExpression(userGoal); expr != "" {
			argsJSON, _ := json.Marshal(map[string]any{"expression": expr})
			return domain.ChatMessage{
				Role:    "assistant",
				Content: fmt.Sprintf("检测到需要精确数值计算，调用安全计算器工具求值：%s", expr),
				ToolCalls: []domain.ToolCall{
					{
						ID:   fmt.Sprintf("call_calc_%d", seqID),
						Type: "function",
						Function: domain.ToolCallFunction{
							Name:      "calculator",
							Arguments: string(argsJSON),
						},
					},
				},
			}, "tool_calls"
		}
	}

	// 场景 D：如果目标询问用量/账单，调用 get_tenant_usage 工具
	if available["get_tenant_usage"] && calledTools["get_tenant_usage"] == 0 &&
		(strings.Contains(userGoal, "用量") || strings.Contains(userGoal, "账单") || strings.Contains(lowerGoal, "usage")) {
		return domain.ChatMessage{
			Role:    "assistant",
			Content: "查询当前租户实时 Token 消耗与 MicroUSD 账单汇总。",
			ToolCalls: []domain.ToolCall{
				{
					ID:   fmt.Sprintf("call_usage_%d", seqID),
					Type: "function",
					Function: domain.ToolCallFunction{
						Name:      "get_tenant_usage",
						Arguments: `{}`,
					},
				},
			},
		}, "tool_calls"
	}

	// 场景 E：如果目标要求建工单，调用 create_support_ticket（测试确定性幂等键）
	if available["create_support_ticket"] && calledTools["create_support_ticket"] == 0 &&
		(strings.Contains(userGoal, "工单") || strings.Contains(lowerGoal, "ticket")) {
		title := userGoal
		if rs := []rune(title); len(rs) > 48 {
			title = string(rs[:48])
		}
		argsJSON, _ := json.Marshal(map[string]any{
			"title":       "Agent Auto Ticket: " + title,
			"severity":    "high",
			"description": "Created autonomously by AetherGate Agent based on user goal: " + userGoal,
		})
		return domain.ChatMessage{
			Role:    "assistant",
			Content: "根据用户要求，调用幂等工单工具创建处理单。",
			ToolCalls: []domain.ToolCall{
				{
					ID:   fmt.Sprintf("call_ticket_%d", seqID),
					Type: "function",
					Function: domain.ToolCallFunction{
						Name:      "create_support_ticket",
						Arguments: string(argsJSON),
					},
				},
			},
		}, "tool_calls"
	}

	// 最终收敛步：汇总全部工具返回的 Observation，输出可溯源的最终回答
	var b strings.Builder
	fmt.Fprintf(&b, "【AetherGate Agent 总结（%s/%s）】\n", channel, req.Model)
	fmt.Fprintf(&b, "针对你的问题“%s”，已完成 %d 次工具调用并汇总核实结果：\n", userGoal, len(observations))
	for i, obs := range observations {
		snippet := strings.TrimSpace(obs.Content)
		if rs := []rune(snippet); len(rs) > 360 {
			snippet = string(rs[:360]) + "..."
		}
		fmt.Fprintf(&b, "\n%d) 工具 `%s` 返回依据：\n%s\n", i+1, obs.ToolName, snippet)
	}
	if len(observations) == 0 {
		b.WriteString("\n当前无需外部工具调用，已直接完成推理回复。")
	}
	return domain.ChatMessage{
		Role:    "assistant",
		Content: b.String(),
	}, "stop"
}

// extractArithmeticExpression 从用户输入中安全提取首个包含运算符的算术表达式片段（如 "(120 + 80) * 15"）。
func extractArithmeticExpression(text string) string {
	var best string
	var cur strings.Builder
	flush := func() {
		cand := strings.TrimSpace(cur.String())
		cur.Reset()
		if cand == "" {
			return
		}
		hasDigit := false
		hasOp := false
		for _, ch := range cand {
			if ch >= '0' && ch <= '9' {
				hasDigit = true
			}
			if ch == '+' || ch == '-' || ch == '*' || ch == '/' {
				hasOp = true
			}
		}
		// 过滤掉诸如 "ERR-4092" 或纯日期，仅保留两侧均含数字的真实算术式
		if hasDigit && hasOp && len(cand) > len(best) {
			trimmed := strings.Trim(cand, " +-*/.")
			if strings.ContainsAny(trimmed, "+-*/") {
				best = trimmed
			}
		}
	}

	for _, ch := range text {
		if (ch >= '0' && ch <= '9') || ch == '.' || ch == '+' || ch == '-' || ch == '*' || ch == '/' || ch == '(' || ch == ')' || ch == ' ' {
			cur.WriteRune(ch)
		} else {
			flush()
		}
	}
	flush()

	// 排除孤立单个短横线连接编号（如 "2026-04-01" 中的纯减号长串如果没明确要求计算则忽略）
	if best != "" && !strings.ContainsAny(best, "+*/") {
		lower := strings.ToLower(text)
		if !strings.Contains(text, "计算") && !strings.Contains(text, "算") && !strings.Contains(lower, "calc") && !strings.Contains(lower, "minus") {
			return ""
		}
	}
	return best
}
