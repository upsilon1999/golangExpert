package domain

import (
	"context"
	"encoding/json"
	"time"
)

// TaskType 定义 AetherGate 异步作业队列支持的任务类型。
type TaskType string

const (
	TaskTypeRAGIngest TaskType = "rag:ingest"
	TaskTypeAgentRun  TaskType = "agent:run"
)

// TaskPriority 定义加权优先级队列名称（critical 优先保障交互式 Agent，default 处理文档切片入库）。
type TaskPriority string

const (
	PriorityCritical TaskPriority = "critical"
	PriorityDefault  TaskPriority = "default"
	PriorityLow      TaskPriority = "low"
)

// RAGIngestPayload 是文档异步切片与向量化入库的任务载荷。
type RAGIngestPayload struct {
	TenantID   string `json:"tenant_id"`
	DocumentID string `json:"document_id"`
}

// AgentRunPayload 是 Agent 持久化状态机异步执行的任务载荷。
type AgentRunPayload struct {
	TenantID string `json:"tenant_id"`
	RunID    string `json:"run_id"`
}

// TaskEnvelope 是队列中传输的完整作业信封（携带重试计数与防重键）。
type TaskEnvelope struct {
	ID         string          `json:"id"`
	StreamID   string          `json:"stream_id,omitempty"` // Redis Streams 消息 ID
	Type       TaskType        `json:"type"`
	Priority   TaskPriority    `json:"priority"`
	UniqueKey  string          `json:"unique_key,omitempty"`
	Payload    json.RawMessage `json:"payload"`
	Attempt    int             `json:"attempt"`
	MaxRetries int             `json:"max_retries"`
	EnqueuedAt time.Time       `json:"enqueued_at"`
}

// QueueStats 是运维可观测接口展示的各优先级队列深度与死信计数快照。
type QueueStats struct {
	Backend       string           `json:"backend"`
	PendingByPrio map[string]int64 `json:"pending_by_priority"`
	PELByPrio     map[string]int64 `json:"inflight_pel_by_priority"`
	DLQDepth      int64            `json:"dlq_depth"`
}

// TaskHandler 是 Worker 注册的异步作业处理函数。返回非 nil 错误时队列将触发指数退避重试或进死信。
type TaskHandler func(ctx context.Context, env TaskEnvelope) error

// TaskQueue 抽象异步作业队列（生产模式由 Redis Streams + PEL + XAUTOCLAIM 实现；memory 模式由内存队列实现）。
type TaskQueue interface {
	Enqueue(ctx context.Context, env TaskEnvelope, uniqueTTL time.Duration) (enqueued bool, err error)
	Stats(ctx context.Context) (QueueStats, error)
}
