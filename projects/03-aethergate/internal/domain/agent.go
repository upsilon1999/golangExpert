package domain

import (
	"context"
	"time"
)

// AgentStatus 表示持久化异步 Agent 状态机的生命周期状态。
type AgentStatus string

const (
	AgentStatusPending     AgentStatus = "PENDING"
	AgentStatusRunning     AgentStatus = "RUNNING"
	AgentStatusWaitingTool AgentStatus = "WAITING_TOOL"
	AgentStatusCompleted   AgentStatus = "COMPLETED"
	AgentStatusFailed      AgentStatus = "FAILED"
	AgentStatusTimeout     AgentStatus = "TIMEOUT"
	AgentStatusCancelled   AgentStatus = "CANCELLED"
)

// IsTerminal 判断 Agent 状态是否已进入终态（终态后不可再流转，SSE 订阅自动收尾）。
func (s AgentStatus) IsTerminal() bool {
	switch s {
	case AgentStatusCompleted, AgentStatusFailed, AgentStatusTimeout, AgentStatusCancelled:
		return true
	default:
		return false
	}
}

// StepType 表示单步检查点的事件类型。
type StepType string

const (
	StepTypeThought     StepType = "thought"
	StepTypeToolCall    StepType = "tool_call"
	StepTypeToolResult  StepType = "tool_result"
	StepTypeFinalAnswer StepType = "final_answer"
	StepTypeError       StepType = "error"
)

// AgentRun 是 Agent 异步工作流运行实例的纯领域实体（含乐观锁 Version 与租约 LeaseExpiresAt）。
type AgentRun struct {
	ID                string      `json:"id"`
	TenantID          string      `json:"tenant_id"`
	APIKeyID          int64       `json:"api_key_id"`
	Goal              string      `json:"goal"`
	Model             string      `json:"model"`
	Status            AgentStatus `json:"status"`
	Version           int64       `json:"version"`
	LeaseOwner        string      `json:"lease_owner,omitempty"`
	LeaseExpiresAt    *time.Time  `json:"lease_expires_at,omitempty"`
	CancelRequested   bool        `json:"cancel_requested"`
	MaxSteps          int         `json:"max_steps"`
	MaxTotalTokens    int         `json:"max_total_tokens"`
	TimeoutSec        int         `json:"timeout_sec"`
	CurrentStep       int         `json:"current_step"`
	TotalTokens       int         `json:"total_tokens"`
	TotalCostMicroUSD int64       `json:"total_cost_micro_usd"`
	TotalCostUSD      string      `json:"total_cost_usd"`
	FinalAnswer       string      `json:"final_answer,omitempty"`
	ErrorMessage      string      `json:"error_message,omitempty"`
	CreatedAt         time.Time   `json:"created_at"`
	UpdatedAt         time.Time   `json:"updated_at"`
	FinishedAt        *time.Time  `json:"finished_at,omitempty"`
}

// AgentStep 表示 Agent 状态机的一条不可变持久化检查点记录（UNIQUE(run_id, step_no)）。
type AgentStep struct {
	ID             int64     `json:"id"`
	RunID          string    `json:"run_id"`
	StepNo         int       `json:"step_no"`
	StepType       StepType  `json:"step_type"`
	ToolName       string    `json:"tool_name,omitempty"`
	ToolCallID     string    `json:"tool_call_id,omitempty"`
	ToolArgs       string    `json:"tool_args,omitempty"`
	ToolOutput     string    `json:"tool_output,omitempty"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	Content        string    `json:"content,omitempty"`
	TokensUsed     int       `json:"tokens_used"`
	LatencyMs      int64     `json:"latency_ms"`
	CreatedAt      time.Time `json:"created_at"`
}

// AgentRunProgress 是控制面或 Worker 更新运行态时的显式补丁。
type AgentRunProgress struct {
	Status            AgentStatus
	LeaseOwner        string
	LeaseExpiresAt    *time.Time
	CurrentStep       int
	TotalTokens       int
	TotalCostMicroUSD int64
	FinalAnswer       string
	ErrorMessage      string
	FinishedAt        *time.Time
}

// SupportTicket 用于演示“写副作用工具 + 确定性 idempotency_key 精确一次执行”。
type SupportTicket struct {
	ID             string    `json:"id"`
	TenantID       string    `json:"tenant_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Title          string    `json:"title"`
	Severity       string    `json:"severity"`
	Description    string    `json:"description"`
	CreatedAt      time.Time `json:"created_at"`
}

// AgentRepository 定义持久化 Agent 状态机仓储契约。
type AgentRepository interface {
	CreateRun(ctx context.Context, run AgentRun) (AgentRun, error)
	GetRun(ctx context.Context, tenantID, runID string) (AgentRun, error)
	GetRunByID(ctx context.Context, runID string) (AgentRun, error)
	ListRuns(ctx context.Context, tenantID string, limit int) ([]AgentRun, error)

	// ClaimRunLease 使用乐观锁原子抢占运行权并写入租约（仅允许 PENDING 或租约已过期的 RUNNING/WAITING_TOOL）。
	ClaimRunLease(ctx context.Context, runID, workerID string, leaseTTL time.Duration) (AgentRun, error)
	// UpdateRunProgress 基于预期版本号更新运行进度与租约；若版本冲突返回 ErrOptimisticLock。
	UpdateRunProgress(ctx context.Context, runID string, expectedVersion int64, p AgentRunProgress) (AgentRun, error)
	// RequestCancel 标记协作式取消（cancel_requested=true）；若仍处于 PENDING 则直接转为 CANCELLED。
	RequestCancel(ctx context.Context, tenantID, runID string) (AgentRun, error)
	// FindExpiredLeaseRuns 捞取租约已过期但仍停留在 RUNNING / WAITING_TOOL 的孤儿任务（崩溃恢复巡检用）。
	FindExpiredLeaseRuns(ctx context.Context, now time.Time, limit int) ([]AgentRun, error)

	// AppendStep 幂等追加一条检查点步骤（按 (run_id, step_no) 唯一约束防止重跑重复写入）。
	AppendStep(ctx context.Context, step AgentStep) (AgentStep, error)
	ListSteps(ctx context.Context, runID string, afterStepNo int) ([]AgentStep, error)

	// CreateTicketIdempotent 幂等创建工单（若 idempotency_key 已存在则返回原工单且 created=false）。
	CreateTicketIdempotent(ctx context.Context, ticket SupportTicket) (saved SupportTicket, created bool, err error)
	ListTickets(ctx context.Context, tenantID string, limit int) ([]SupportTicket, error)
}

// AgentProgressNotice 是跨进程实时通知（Redis Pub/Sub 或内存事件总线）载荷，
// 仅作为“唤醒 SSE 订阅端立刻去数据库拉新步骤”的轻量信号，数据库仍是唯一真相源。
type AgentProgressNotice struct {
	RunID  string      `json:"run_id"`
	StepNo int         `json:"step_no"`
	Status AgentStatus `json:"status"`
}

// ProgressNotifier 抽象 Agent 步骤推进的实时通知总线（跨进程用 Redis Pub/Sub，memory 模式用内存通道）。
type ProgressNotifier interface {
	Publish(ctx context.Context, notice AgentProgressNotice) error
	Subscribe(ctx context.Context, runID string) (<-chan AgentProgressNotice, func())
}
