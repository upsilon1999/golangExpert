package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/rag"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
)

// ToolContext 由 Go 运行时注入给每个工具的受信任上下文。
// 安全红线：TenantID 与 IdempotencyKey 永远由 Go 引擎注入，严禁信任 LLM 生成的 JSON 参数里的租户 ID！
type ToolContext struct {
	TenantID       string
	RunID          string
	StepNo         int
	IdempotencyKey string
}

// Tool 定义 Agent 安全工具契约。
type Tool interface {
	Definition() domain.ToolDefinition
	ReadOnly() bool
	Execute(ctx context.Context, tctx ToolContext, rawArgs json.RawMessage) (string, error)
}

// Registry 是白名单工具注册表，统一负责：
// 1. 工具名白名单校验（阻断模型幻觉伪造的工具名）；
// 2. 单工具独立 context.WithTimeout 隔离（不让单个慢工具拖垮整个 Agent）；
// 3. UTF-8 rune 安全输出截断（防止单个工具吐回 500KB 报文引发 O(N^2) Token 爆炸）；
// 4. Prometheus 工具延迟指标记录。
type Registry struct {
	mu      sync.RWMutex
	tools   map[string]Tool
	order   []string
	metrics *telemetry.Metrics
}

func NewRegistry(metrics *telemetry.Metrics) *Registry {
	return &Registry{
		tools:   make(map[string]Tool),
		metrics: metrics,
	}
}

func (r *Registry) Register(t Tool) {
	name := t.Definition().Function.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
}

func (r *Registry) Definitions() []domain.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.ToolDefinition, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name].Definition())
	}
	return out
}

func (r *Registry) Execute(
	ctx context.Context,
	tctx ToolContext,
	name string,
	rawArgs string,
	toolTimeout time.Duration,
	maxOutputRunes int,
) (string, time.Duration, error) {
	start := time.Now()
	r.mu.RLock()
	tool, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return "", time.Since(start), fmt.Errorf("tool %q is not in whitelist", name)
	}

	if toolTimeout <= 0 {
		toolTimeout = 10 * time.Second
	}
	if maxOutputRunes <= 0 {
		maxOutputRunes = 2000
	}

	argsBytes := json.RawMessage(strings.TrimSpace(rawArgs))
	if len(argsBytes) == 0 {
		argsBytes = json.RawMessage(`{}`)
	}
	if !json.Valid(argsBytes) {
		return "", time.Since(start), fmt.Errorf("invalid JSON arguments for tool %q", name)
	}

	toolCtx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()

	out, err := tool.Execute(toolCtx, tctx, argsBytes)
	dur := time.Since(start)
	if r.metrics != nil {
		r.metrics.AgentToolDuration.WithLabelValues(name).Observe(dur.Seconds())
	}
	if err != nil {
		return "", dur, err
	}
	return truncateRunes(out, maxOutputRunes), dur, nil
}

func truncateRunes(s string, maxRunes int) string {
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "\n...[truncated by ToolRegistry]"
}

// =============================================================================
// 内置工具 1：search_knowledge_base（租户隔离的混合 RAG RRF 检索）
// =============================================================================

type KnowledgeSearchTool struct {
	ragSvc *rag.Service
}

func NewKnowledgeSearchTool(ragSvc *rag.Service) *KnowledgeSearchTool {
	return &KnowledgeSearchTool{ragSvc: ragSvc}
}

func (t *KnowledgeSearchTool) ReadOnly() bool { return true }

func (t *KnowledgeSearchTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Type: "function",
		Function: domain.ToolFunctionDef{
			Name:        "search_knowledge_base",
			Description: "Search the current tenant's enterprise knowledge base using pgvector + full-text RRF hybrid retrieval. Always use this tool to look up internal docs, error codes, SOPs, and architecture rules.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Search query keywords or natural language question",
					},
					"top_k": map[string]any{
						"type":        "integer",
						"description": "Number of chunks to return (1-10, default 3)",
					},
				},
				"required": []string{"query"},
			},
		},
	}
}

func (t *KnowledgeSearchTool) Execute(ctx context.Context, tctx ToolContext, rawArgs json.RawMessage) (string, error) {
	if t.ragSvc == nil {
		return "", errors.New("rag service not configured")
	}
	var args struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("parse search_knowledge_base args: %w", err)
	}
	args.Query = strings.TrimSpace(args.Query)
	if args.Query == "" {
		return "", errors.New("query parameter must not be empty")
	}
	if args.TopK <= 0 || args.TopK > 10 {
		args.TopK = 3
	}

	// 强制注入运行时 tctx.TenantID，彻底杜绝 Prompt 注入跨租户越权查文档！
	hits, err := t.ragSvc.Search(ctx, tctx.TenantID, args.Query, args.TopK)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "知识库中未检索到与该问题相关的已就绪文档片段。", nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "共检索到 %d 条最相关的知识片段（已按 RRF 融合排序）：\n", len(hits))
	for i, h := range hits {
		fmt.Fprintf(&b, "[来源#%d | 文档:%s | 章节:%s | RRF=%.4f | 向量排:%d | 全文排:%d]\n%s\n\n",
			i+1, h.DocumentTitle, h.SectionTitle, h.RRFScore, h.VectorRank, h.FullTextRank, h.Content)
	}
	return strings.TrimSpace(b.String()), nil
}

// =============================================================================
// 内置工具 2：calculator（纯 Go 递归下降安全四则运算器，零 eval / 零命令注入）
// =============================================================================

type CalculatorTool struct{}

func NewCalculatorTool() *CalculatorTool { return &CalculatorTool{} }

func (t *CalculatorTool) ReadOnly() bool { return true }

func (t *CalculatorTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Type: "function",
		Function: domain.ToolFunctionDef{
			Name:        "calculator",
			Description: "Safely evaluate mathematical arithmetic expressions (+, -, *, /, parentheses) for cost, quota, or capacity estimation.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expression": map[string]any{
						"type":        "string",
						"description": "Arithmetic expression such as '(120 + 80) * 15 / 100'",
					},
				},
				"required": []string{"expression"},
			},
		},
	}
}

func (t *CalculatorTool) Execute(_ context.Context, _ ToolContext, rawArgs json.RawMessage) (string, error) {
	var args struct {
		Expression string `json:"expression"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("parse calculator args: %w", err)
	}
	val, err := EvalArithmetic(args.Expression)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`{"expression":%q,"result":%s}`, strings.TrimSpace(args.Expression), strconv.FormatFloat(val, 'f', -1, 64)), nil
}

// EvalArithmetic 是零外部依赖的安全递归下降四则运算求值器（严格白名单字符集 + 括号深度上限 + 除零检查）。
func EvalArithmetic(expr string) (float64, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return 0, errors.New("expression is empty")
	}
	if len(expr) > 256 {
		return 0, errors.New("expression too long")
	}
	p := &arithParser{s: expr}
	val, err := p.parseExpr(0)
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.s) {
		return 0, fmt.Errorf("unexpected character %q at position %d", p.s[p.pos], p.pos)
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, errors.New("result is not a finite number")
	}
	return val, nil
}

type arithParser struct {
	s   string
	pos int
}

func (p *arithParser) skipSpace() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *arithParser) parseExpr(depth int) (float64, error) {
	if depth > 32 {
		return 0, errors.New("expression nesting too deep")
	}
	left, err := p.parseTerm(depth + 1)
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.s) {
			return left, nil
		}
		op := p.s[p.pos]
		if op != '+' && op != '-' {
			return left, nil
		}
		p.pos++
		right, err := p.parseTerm(depth + 1)
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
	}
}

func (p *arithParser) parseTerm(depth int) (float64, error) {
	left, err := p.parseFactor(depth + 1)
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.s) {
			return left, nil
		}
		op := p.s[p.pos]
		if op != '*' && op != '/' {
			return left, nil
		}
		p.pos++
		right, err := p.parseFactor(depth + 1)
		if err != nil {
			return 0, err
		}
		if op == '*' {
			left *= right
		} else {
			if right == 0 {
				return 0, errors.New("division by zero")
			}
			left /= right
		}
	}
}

func (p *arithParser) parseFactor(depth int) (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.s) {
		return 0, errors.New("unexpected end of expression")
	}
	switch p.s[p.pos] {
	case '+':
		p.pos++
		return p.parseFactor(depth + 1)
	case '-':
		p.pos++
		v, err := p.parseFactor(depth + 1)
		return -v, err
	case '(':
		p.pos++
		v, err := p.parseExpr(depth + 1)
		if err != nil {
			return 0, err
		}
		p.skipSpace()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			return 0, errors.New("missing closing parenthesis")
		}
		p.pos++
		return v, nil
	default:
		start := p.pos
		hasDot := false
		for p.pos < len(p.s) {
			ch := p.s[p.pos]
			if ch >= '0' && ch <= '9' {
				p.pos++
			} else if ch == '.' && !hasDot {
				hasDot = true
				p.pos++
			} else {
				break
			}
		}
		if start == p.pos {
			return 0, fmt.Errorf("expected number at position %d", p.pos)
		}
		return strconv.ParseFloat(p.s[start:p.pos], 64)
	}
}

// =============================================================================
// 内置工具 3：get_tenant_usage（租户隔离的只读账单查询工具）
// =============================================================================

type TenantUsageTool struct {
	usageRepo domain.UsageRepository
}

func NewTenantUsageTool(usageRepo domain.UsageRepository) *TenantUsageTool {
	return &TenantUsageTool{usageRepo: usageRepo}
}

func (t *TenantUsageTool) ReadOnly() bool { return true }

func (t *TenantUsageTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Type: "function",
		Function: domain.ToolFunctionDef{
			Name:        "get_tenant_usage",
			Description: "Get the current tenant's aggregated LLM token usage and cost summary in MicroUSD.",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func (t *TenantUsageTool) Execute(ctx context.Context, tctx ToolContext, _ json.RawMessage) (string, error) {
	if t.usageRepo == nil {
		return "", errors.New("usage repository not configured")
	}
	sum, err := t.usageRepo.SummarizeUsage(ctx, tctx.TenantID)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(sum)
	return string(raw), nil
}

// =============================================================================
// 内置工具 4：create_support_ticket（写副作用工具 + 确定性 idempotency_key 精确一次保障）
// =============================================================================

type CreateSupportTicketTool struct {
	agentRepo domain.AgentRepository
}

func NewCreateSupportTicketTool(agentRepo domain.AgentRepository) *CreateSupportTicketTool {
	return &CreateSupportTicketTool{agentRepo: agentRepo}
}

func (t *CreateSupportTicketTool) ReadOnly() bool { return false }

func (t *CreateSupportTicketTool) Definition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Type: "function",
		Function: domain.ToolFunctionDef{
			Name:        "create_support_ticket",
			Description: "Create an idempotent internal support ticket when the user explicitly requests opening a ticket or incident report.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":       map[string]any{"type": "string", "description": "Ticket title"},
					"severity":    map[string]any{"type": "string", "enum": []string{"low", "medium", "high", "critical"}},
					"description": map[string]any{"type": "string", "description": "Detailed incident description"},
				},
				"required": []string{"title", "description"},
			},
		},
	}
}

func (t *CreateSupportTicketTool) Execute(ctx context.Context, tctx ToolContext, rawArgs json.RawMessage) (string, error) {
	var args struct {
		Title       string `json:"title"`
		Severity    string `json:"severity"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("parse create_support_ticket args: %w", err)
	}
	args.Title = strings.TrimSpace(args.Title)
	args.Description = strings.TrimSpace(args.Description)
	if args.Title == "" || args.Description == "" {
		return "", errors.New("title and description are required")
	}
	if args.Severity == "" {
		args.Severity = "medium"
	}

	// 核心生产范式：将引擎生成的确定性 step_idempotency_key 透传到数据库 UNIQUE 约束，
	// 即使 Worker 崩溃重跑当前步骤，同一工单也严格只创建一次！
	saved, created, err := t.agentRepo.CreateTicketIdempotent(ctx, domain.SupportTicket{
		ID:             "tkt-" + uuid.NewString()[:10],
		TenantID:       tctx.TenantID,
		IdempotencyKey: tctx.IdempotencyKey,
		Title:          args.Title,
		Severity:       args.Severity,
		Description:    args.Description,
	})
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]any{
		"ticket_id":       saved.ID,
		"created":         created,
		"idempotency_key": saved.IdempotencyKey,
		"severity":        saved.Severity,
		"title":           saved.Title,
	})
	return string(raw), nil
}
