package agent

import (
	"encoding/json"
	"errors"
	"time"
)

// RunStatus 表示一个持久化 Agent 任务的生命周期状态。
type RunStatus string

const (
	StatusPending     RunStatus = "PENDING"
	StatusRunning     RunStatus = "RUNNING"
	StatusWaitingTool RunStatus = "WAITING_TOOL"
	StatusCompleted   RunStatus = "COMPLETED"
	StatusFailed      RunStatus = "FAILED"
	StatusTimeout     RunStatus = "TIMEOUT"
	StatusCancelled   RunStatus = "CANCELLED"
)

// IsTerminal 判断状态是否已终结（终结后不可再被 Worker 抢占恢复）。
func (s RunStatus) IsTerminal() bool {
	switch s {
	case StatusCompleted, StatusFailed, StatusTimeout, StatusCancelled:
		return true
	default:
		return false
	}
}

// StepType 区分持久化的单步审计记录类型。
type StepType string

const (
	StepLLMThought   StepType = "LLM_THOUGHT"
	StepToolCall     StepType = "TOOL_CALL"
	StepFinalAnswer  StepType = "FINAL_ANSWER"
	StepSystemNotice StepType = "SYSTEM_NOTICE"
)

// 领域级哨兵错误，便于外层用 errors.Is 精准映射到终态与 HTTP/观测指标。
var (
	ErrMaxStepsExceeded    = errors.New("agent: max steps budget exceeded")
	ErrTokenBudgetExceeded = errors.New("agent: max token budget exceeded")
	ErrLoopDetected        = errors.New("agent: repeated identical tool call loop detected")
	ErrRunCancelled        = errors.New("agent: run cancelled by user")
	ErrRunTimeout          = errors.New("agent: run wall-clock timeout exceeded")
	ErrWorkerCrashed       = errors.New("agent: simulated worker crash before completion")
	ErrOptimisticLock      = errors.New("agent: optimistic lock conflict (version mismatch)")
	ErrRunNotFound         = errors.New("agent: run not found")
	ErrToolNotFound        = errors.New("agent: tool not registered")
	ErrToolValidation      = errors.New("agent: tool arguments failed schema validation")
)

// Message 对应发送给 LLM 的对话消息（兼容 OpenAI Chat Completions 角色语义）。
type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall 表示 LLM 输出的结构化“调用工具意图”（注意：LLM 本身绝不执行代码）。
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolDefinition 定义工具契约，供 LLM 理解参数并在 Go 侧强制执行安全校验与超时。
type ToolDefinition struct {
	Name           string        `json:"name"`
	Description    string        `json:"description"`
	RequiredFields []string      `json:"required_fields"`
	SideEffect     bool          `json:"side_effect"` // true 表示写操作（发工单/扣款/发邮件），必须要求幂等键
	Timeout        time.Duration `json:"timeout"`
}

// BudgetPolicy 封装 Agent 的四维硬熔断边界，防止失控死循环烧穿预算。
type BudgetPolicy struct {
	MaxSteps               int           // 最大 ReAct 迭代步数（例如 8）
	MaxTotalTokens         int           // 单次 Run 允许消耗的累计总 Token 上限（Prompt + Completion）
	RunTimeout             time.Duration // 整个异步 Run 的最大墙钟超时
	DefaultToolTimeout     time.Duration // 单个工具未单独配置超时时的兜底超时
	MaxToolOutputBytes     int           // 工具输出最大保留字节数（防工具返回 2MB JSON 撑爆上下文）
	MaxConsecutiveSameCall int           // 连续完全相同工具+参数调用的熔断阈值（例如 2 次即判定陷入死循环）
}

// DefaultBudgetPolicy 返回保守且安全的生产默认预算策略。
func DefaultBudgetPolicy() BudgetPolicy {
	return BudgetPolicy{
		MaxSteps:               6,
		MaxTotalTokens:         8000,
		RunTimeout:             30 * time.Second,
		DefaultToolTimeout:     3 * time.Second,
		MaxToolOutputBytes:     2048,
		MaxConsecutiveSameCall: 2,
	}
}

// AgentRun 对应数据库中持久化的 agent_runs 主表记录。
type AgentRun struct {
	ID                    string    `json:"id"`
	TenantID              string    `json:"tenant_id"`
	Goal                  string    `json:"goal"`
	Status                RunStatus `json:"status"`
	CurrentStep           int       `json:"current_step"`
	TotalPromptTokens     int       `json:"total_prompt_tokens"`
	TotalCompletionTokens int       `json:"total_completion_tokens"`
	FinalAnswer           string    `json:"final_answer,omitempty"`
	ErrorMessage          string    `json:"error_message,omitempty"`
	Version               int64     `json:"version"` // 乐观锁版本号，防止两个 Worker 同时覆写同一 Run
	LeaseOwner            string    `json:"lease_owner,omitempty"`
	LeaseExpiresAt        time.Time `json:"lease_expires_at"`
	CancelRequested       bool      `json:"cancel_requested"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// TotalTokens 返回当前累计已消耗的 Prompt + Completion 总 Token 数。
func (r *AgentRun) TotalTokens() int {
	return r.TotalPromptTokens + r.TotalCompletionTokens
}

// AgentStep 对应数据库中持久化的 agent_steps 检查点明细表。
// 每完成一个关键状态推进就落库一条 Step，Worker 宕机重启后靠它精确断点续跑。
type AgentStep struct {
	RunID            string          `json:"run_id"`
	StepNo           int             `json:"step_no"`
	Type             StepType        `json:"type"`
	Thought          string          `json:"thought,omitempty"`
	ToolName         string          `json:"tool_name,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	ToolArgs         json.RawMessage `json:"tool_args,omitempty"`
	IdempotencyKey   string          `json:"idempotency_key,omitempty"`
	Output           string          `json:"output"`
	ToolError        string          `json:"tool_error,omitempty"`
	PromptTokens     int             `json:"prompt_tokens"`
	CompletionTokens int             `json:"completion_tokens"`
	DurationMs       int64           `json:"duration_ms"`
	CreatedAt        time.Time       `json:"created_at"`
}

// ProgressEvent 是通过 SSE 实时推送给客户端的增量进度事件。
type ProgressEvent struct {
	Seq       int       `json:"seq"`
	RunID     string    `json:"run_id"`
	Status    RunStatus `json:"status"`
	StepNo    int       `json:"step_no"`
	Type      StepType  `json:"type"`
	Summary   string    `json:"summary"`
	Timestamp time.Time `json:"timestamp"`
}
