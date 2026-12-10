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
		if m.Role == "user" {
			lastUserPrompt = m.Content
		}
	}
	if promptTokens == 0 {
		promptTokens = 4
	}

	chunks := buildMockReplyChunks(channel, req.Model, lastUserPrompt, parseIntHeader(r, "X-Mock-Chunk-Count"), parseIntHeader(r, "X-Mock-Chunk-Bytes"))
	fullReply := strings.Join(chunks, "")
	completionTokens := domain.EstimateTokens(fullReply)
	if req.MaxTokens > 0 && completionTokens > req.MaxTokens {
		completionTokens = req.MaxTokens
	}
	chatID := fmt.Sprintf("chatcmpl-mock-%s-%d", channel, s.seq.Add(1))
	created := time.Now().Unix()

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
