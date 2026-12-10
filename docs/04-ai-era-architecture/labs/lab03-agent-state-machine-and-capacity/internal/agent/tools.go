package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// ToolHandler 定义安全工具的函数签名：
// 1. 强制透传 ctx（响应单工具超时与整任务取消）；
// 2. 透传确定性 idempotencyKey，保证写操作工具在崩溃重试时绝不重复产生副作用。
type ToolHandler func(ctx context.Context, args json.RawMessage, idempotencyKey string) (string, error)

type registeredTool struct {
	def     ToolDefinition
	handler ToolHandler
	calls   atomic.Int64
}

// ToolRegistry 管理允许被 Agent 调用的白名单工具，统一执行参数校验、超时控制与结果安全截断。
type ToolRegistry struct {
	mu    sync.RWMutex
	tools map[string]*registeredTool
}

func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		tools: make(map[string]*registeredTool),
	}
}

func (r *ToolRegistry) Register(def ToolDefinition, handler ToolHandler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[def.Name] = &registeredTool{
		def:     def,
		handler: handler,
	}
}

// Definitions 返回给 LLM 的只读工具清单。
func (r *ToolRegistry) Definitions() []ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ToolDefinition, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t.def)
	}
	return out
}

// CallCount 返回某工具真实被调用的次数（用于测试与验证断点续跑绝不重跑已完成步骤）。
func (r *ToolRegistry) CallCount(name string) int64 {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return 0
	}
	return t.calls.Load()
}

// Execute 执行白名单工具调用，内建四大安全防线：
// 1. 工具名白名单检查（防止幻觉编造不存在的工具）
// 2. JSON Schema 必填字段校验（拒绝畸形或缺失参数）
// 3. 独立工具超时隔离（防止单个慢 API 拖死整个 Worker）
// 4. UTF-8 安全字节截断（防止工具返回超大报文瞬间撑爆 LLM 上下文窗口与账单）
func (r *ToolRegistry) Execute(
	ctx context.Context,
	call ToolCall,
	idempotencyKey string,
	defaultTimeout time.Duration,
	maxOutputBytes int,
) (string, error) {
	r.mu.RLock()
	t, ok := r.tools[call.Name]
	r.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrToolNotFound, call.Name)
	}

	if err := validateArgs(t.def, call.Arguments); err != nil {
		return "", err
	}

	timeout := t.def.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	toolCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	t.calls.Add(1)
	rawOut, err := t.handler(toolCtx, call.Arguments, idempotencyKey)
	if err != nil {
		return "", err
	}

	return truncateUTF8(rawOut, maxOutputBytes), nil
}

func validateArgs(def ToolDefinition, raw json.RawMessage) error {
	if len(raw) == 0 {
		if len(def.RequiredFields) == 0 {
			return nil
		}
		return fmt.Errorf("%w: tool %q missing required fields %v", ErrToolValidation, def.Name, def.RequiredFields)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("%w: tool %q arguments must be a valid JSON object", ErrToolValidation, def.Name)
	}
	for _, field := range def.RequiredFields {
		v, exists := obj[field]
		if !exists || v == nil {
			return fmt.Errorf("%w: tool %q missing required field %q", ErrToolValidation, def.Name, field)
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			return fmt.Errorf("%w: tool %q required field %q cannot be empty", ErrToolValidation, def.Name, field)
		}
	}
	return nil
}

// truncateUTF8 在严格满足 maxBytes 字节上限的同时，按完整 UTF-8 rune 边界安全截断，绝不产生乱码。
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const suffix = "...[truncated]"
	if maxBytes <= len(suffix) {
		return suffix[:maxBytes]
	}
	limit := maxBytes - len(suffix)
	cut := 0
	for idx, r := range s {
		rLen := utf8.RuneLen(r)
		if idx+rLen > limit {
			break
		}
		cut = idx + rLen
	}
	return s[:cut] + suffix
}

// SideEffectTicketLedger 模拟一个支持幂等键去重的外部工单系统（写操作副作用工具）。
// 即使 Agent 在“调用工单 API 成功”与“落库 Step 检查点”之间发生崩溃，重试携相同 idempotencyKey 也不会建重复工单！
type SideEffectTicketLedger struct {
	mu       sync.Mutex
	byKey    map[string]string // idempotencyKey -> ticketID
	created  int
}

func NewSideEffectTicketLedger() *SideEffectTicketLedger {
	return &SideEffectTicketLedger{
		byKey: make(map[string]string),
	}
}

func (l *SideEffectTicketLedger) CreateTicket(idempotencyKey, title string) (ticketID string, deduplicated bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if existing, ok := l.byKey[idempotencyKey]; ok {
		return existing, true
	}
	l.created++
	ticketID = fmt.Sprintf("INC-%04d", l.created)
	l.byKey[idempotencyKey] = ticketID
	return ticketID, false
}

func (l *SideEffectTicketLedger) CreatedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.created
}

// RegisterDemoTools 向注册表装载 4 个覆盖生产典型场景的演示工具。
func RegisterDemoTools(reg *ToolRegistry, ledger *SideEffectTicketLedger) {
	// 1. 只读知识库检索工具（模拟对接 04a 的 RAG 混合检索）
	reg.Register(ToolDefinition{
		Name:           "search_kb",
		Description:    "检索企业知识库中关于错误码、运维排障与配额策略的权威文档",
		RequiredFields: []string{"query"},
		SideEffect:     false,
		Timeout:        2 * time.Second,
	}, func(ctx context.Context, args json.RawMessage, _ string) (string, error) {
		var in struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(args, &in)
		q := strings.ToLower(in.Query)
		switch {
		case strings.Contains(q, "4092") || strings.Contains(q, "pgvector"):
			return `[来源:运维手册#ERR_PGV_4092] HNSW 索引操作符类必须为 vector_cosine_ops；多租户小客户召回为空需开启 hnsw.iterative_scan=relaxed_order。`, nil
		case strings.Contains(q, "sse") || strings.Contains(q, "断连"):
			return `[来源:网关手册#SSE] 必须将 r.Context() 传入上游请求并在每帧调用 ResponseController.Flush()，客户端断连时立即取消上游止损。`, nil
		default:
			return fmt.Sprintf(`[来源:通用知识库] 已检索关键词 %q：建议按 10 分钟排障 SOP 检查 Grafana RED 面板与 Jaeger Trace。`, in.Query), nil
		}
	})

	// 2. 只读成本计算工具（确定性计算绝不交给 LLM 心算！）
	reg.Register(ToolDefinition{
		Name:           "calc_token_cost",
		Description:    "精确计算指定输入/输出 Token 数量对应的美元费用（单位：USD）",
		RequiredFields: []string{"input_tokens", "output_tokens"},
		SideEffect:     false,
		Timeout:        1 * time.Second,
	}, func(ctx context.Context, args json.RawMessage, _ string) (string, error) {
		var in struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return "", err
		}
		// 演示费率：输入 $1.00 / 1M tokens，输出 $3.00 / 1M tokens（使用整数微美元避免浮点误差）
		microUSD := in.InputTokens*1 + in.OutputTokens*3
		usd := float64(microUSD) / 1_000_000.0
		return fmt.Sprintf(`{"input_tokens":%d,"output_tokens":%d,"micro_usd":%d,"usd":%.6f}`,
			in.InputTokens, in.OutputTokens, microUSD, usd), nil
	})

	// 3. 写副作用工具（发运维工单），演示确定性 IdempotencyKey 防重复建单
	reg.Register(ToolDefinition{
		Name:           "create_ticket",
		Description:    "在工单系统创建一条故障跟进工单（写副作用工具，支持幂等键防重）",
		RequiredFields: []string{"title"},
		SideEffect:     true,
		Timeout:        2 * time.Second,
	}, func(ctx context.Context, args json.RawMessage, idempotencyKey string) (string, error) {
		var in struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(args, &in)
		id, dedup := ledger.CreateTicket(idempotencyKey, in.Title)
		return fmt.Sprintf(`{"ticket_id":%q,"title":%q,"deduplicated":%v,"idempotency_key":%q}`,
			id, in.Title, dedup, idempotencyKey), nil
	})

	// 4. 慢下游工具（模拟第三方 HTTP 接口卡死，测试单工具超时熔断与零协程泄漏）
	reg.Register(ToolDefinition{
		Name:           "slow_external_api",
		Description:    "模拟一个响应极慢的外部 HTTP 查询接口",
		RequiredFields: []string{"endpoint"},
		SideEffect:     false,
		Timeout:        150 * time.Millisecond,
	}, func(ctx context.Context, args json.RawMessage, _ string) (string, error) {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("external api aborted: %w", ctx.Err())
		case <-timer.C:
			return `{"ok":true}`, nil
		}
	})
}
