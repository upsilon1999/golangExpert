package agent

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Store 是 Agent 持久化状态机的消费方小接口。
// 在 Mini-Lab 中用 MemoryStore 完整模拟数据库行为；在项目三 AetherGate 中可无缝替换为 PostgreSQL + GORM 实现。
type Store interface {
	CreateRun(ctx context.Context, run *AgentRun) error
	GetRun(ctx context.Context, runID string) (*AgentRun, error)
	// ClaimNextRun 抢占一个 PENDING 或租约已过期（原 Worker 疑似宕机）的 RUNNING/WAITING_TOOL 任务。
	// 对应 PostgreSQL 的 SELECT ... FOR UPDATE SKIP LOCKED + 更新 lease_owner/lease_expires_at。
	ClaimNextRun(ctx context.Context, workerID string, leaseTTL time.Duration) (*AgentRun, error)
	// SaveStepAndAdvanceRun 在同一个原子操作内落盘步骤检查点并推进主表状态与乐观锁版本号。
	SaveStepAndAdvanceRun(ctx context.Context, run *AgentRun, step *AgentStep) error
	UpdateRunStatus(ctx context.Context, run *AgentRun) error
	RequestCancel(ctx context.Context, runID string) error
	IsCancelRequested(ctx context.Context, runID string) (bool, error)
	ListSteps(ctx context.Context, runID string) ([]AgentStep, error)
}

// MemoryStore 是线程安全、返回深拷贝、严格执行乐观锁与租约过期接管的内存存储实现。
type MemoryStore struct {
	mu    sync.Mutex
	runs  map[string]*AgentRun
	order []string
	steps map[string][]AgentStep
	nowFn func() time.Time
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		runs:  make(map[string]*AgentRun),
		steps: make(map[string][]AgentStep),
		nowFn: time.Now,
	}
}

// SetClock 允许单测精准推进时钟来验证“租约过期后新 Worker 接管断点续跑”，告别 flaky time.Sleep！
func (s *MemoryStore) SetClock(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nowFn = fn
}

func (s *MemoryStore) CreateRun(_ context.Context, run *AgentRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.runs[run.ID]; exists {
		return fmt.Errorf("agent store: run %q already exists", run.ID)
	}
	now := s.nowFn()
	cp := *run
	if cp.Status == "" {
		cp.Status = StatusPending
	}
	if cp.Version == 0 {
		cp.Version = 1
	}
	cp.CreatedAt = now
	cp.UpdatedAt = now
	s.runs[cp.ID] = &cp
	s.order = append(s.order, cp.ID)
	*run = cp
	return nil
}

func (s *MemoryStore) GetRun(_ context.Context, runID string) (*AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return nil, ErrRunNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryStore) ClaimNextRun(_ context.Context, workerID string, leaseTTL time.Duration) (*AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn()
	for _, id := range s.order {
		r := s.runs[id]
		if r.Status.IsTerminal() {
			continue
		}
		// 可抢占条件：
		// 1. 新提交的 PENDING 任务；
		// 2. 处于 RUNNING/WAITING_TOOL 但租约已过期（说明原 Worker 已崩溃失联，需断点恢复）。
		claimable := r.Status == StatusPending ||
			((r.Status == StatusRunning || r.Status == StatusWaitingTool) && !r.LeaseExpiresAt.IsZero() && now.After(r.LeaseExpiresAt))
		if !claimable {
			continue
		}
		r.Status = StatusRunning
		r.LeaseOwner = workerID
		r.LeaseExpiresAt = now.Add(leaseTTL)
		r.Version++
		r.UpdatedAt = now
		cp := *r
		return &cp, nil
	}
	return nil, nil
}

func (s *MemoryStore) SaveStepAndAdvanceRun(_ context.Context, run *AgentRun, step *AgentStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.runs[run.ID]
	if !ok {
		return ErrRunNotFound
	}
	// 乐观锁校验：防止旧 Worker 复活后覆盖新接管 Worker 的进度（脑裂防护）
	if cur.Version != run.Version {
		return fmt.Errorf("%w: expected v%d, got v%d", ErrOptimisticLock, cur.Version, run.Version)
	}

	if step != nil {
		// 模拟 PostgreSQL UNIQUE(run_id, step_no) 约束，保证同一步检查点不重复写入
		existing := s.steps[run.ID]
		for _, st := range existing {
			if st.StepNo == step.StepNo {
				return fmt.Errorf("agent store: duplicate step %d for run %s", step.StepNo, run.ID)
			}
		}
		stCopy := *step
		if len(step.ToolArgs) > 0 {
			stCopy.ToolArgs = slices.Clone(step.ToolArgs)
		}
		s.steps[run.ID] = append(s.steps[run.ID], stCopy)
	}

	now := s.nowFn()
	next := *run
	next.Version = cur.Version + 1
	next.CancelRequested = cur.CancelRequested // 保留外部取消标记，绝不被 Worker 内存旧值覆盖
	next.UpdatedAt = now
	s.runs[run.ID] = &next
	*run = next
	return nil
}

func (s *MemoryStore) UpdateRunStatus(_ context.Context, run *AgentRun) error {
	return s.SaveStepAndAdvanceRun(context.Background(), run, nil)
}

func (s *MemoryStore) RequestCancel(_ context.Context, runID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.runs[runID]
	if !ok {
		return ErrRunNotFound
	}
	if cur.Status.IsTerminal() {
		return nil
	}
	cur.CancelRequested = true
	cur.UpdatedAt = s.nowFn()
	return nil
}

func (s *MemoryStore) IsCancelRequested(_ context.Context, runID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.runs[runID]
	if !ok {
		return false, ErrRunNotFound
	}
	return cur.CancelRequested, nil
}

func (s *MemoryStore) ListSteps(_ context.Context, runID string) ([]AgentStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.steps[runID]
	out := make([]AgentStep, len(src))
	for i, st := range src {
		out[i] = st
		if len(st.ToolArgs) > 0 {
			out[i].ToolArgs = slices.Clone(st.ToolArgs)
		}
	}
	return out, nil
}
