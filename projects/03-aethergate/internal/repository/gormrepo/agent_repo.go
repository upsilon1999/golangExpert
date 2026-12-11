package gormrepo

import (
	"context"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// =============================================================================
// 未导出 Agent 持久化对象（PO）：严格隔离 GORM 细节
// =============================================================================

type agentRunModel struct {
	ID                string     `gorm:"column:id;primaryKey"`
	TenantID          string     `gorm:"column:tenant_id;not null"`
	APIKeyID          int64      `gorm:"column:api_key_id;not null"`
	Goal              string     `gorm:"column:goal;not null"`
	Model             string     `gorm:"column:model;not null"`
	Status            string     `gorm:"column:status;not null"`
	Version           int64      `gorm:"column:version;not null"`
	LeaseOwner        string     `gorm:"column:lease_owner;not null"`
	LeaseExpiresAt    *time.Time `gorm:"column:lease_expires_at"`
	CancelRequested   bool       `gorm:"column:cancel_requested;not null"`
	MaxSteps          int        `gorm:"column:max_steps;not null"`
	MaxTotalTokens    int        `gorm:"column:max_total_tokens;not null"`
	TimeoutSec        int        `gorm:"column:timeout_sec;not null"`
	CurrentStep       int        `gorm:"column:current_step;not null"`
	TotalTokens       int        `gorm:"column:total_tokens;not null"`
	TotalCostMicroUSD int64      `gorm:"column:total_cost_micro_usd;not null"`
	FinalAnswer       string     `gorm:"column:final_answer;not null"`
	ErrorMessage      string     `gorm:"column:error_message;not null"`
	CreatedAt         time.Time  `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt         time.Time  `gorm:"column:updated_at;autoUpdateTime"`
	FinishedAt        *time.Time `gorm:"column:finished_at"`
}

func (agentRunModel) TableName() string { return "agent_runs" }

func (m agentRunModel) toDomain() domain.AgentRun {
	return domain.AgentRun{
		ID:                m.ID,
		TenantID:          m.TenantID,
		APIKeyID:          m.APIKeyID,
		Goal:              m.Goal,
		Model:             m.Model,
		Status:            domain.AgentStatus(m.Status),
		Version:           m.Version,
		LeaseOwner:        m.LeaseOwner,
		LeaseExpiresAt:    m.LeaseExpiresAt,
		CancelRequested:   m.CancelRequested,
		MaxSteps:          m.MaxSteps,
		MaxTotalTokens:    m.MaxTotalTokens,
		TimeoutSec:        m.TimeoutSec,
		CurrentStep:       m.CurrentStep,
		TotalTokens:       m.TotalTokens,
		TotalCostMicroUSD: m.TotalCostMicroUSD,
		TotalCostUSD:      domain.FormatMicroUSD(m.TotalCostMicroUSD),
		FinalAnswer:       m.FinalAnswer,
		ErrorMessage:      m.ErrorMessage,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
		FinishedAt:        m.FinishedAt,
	}
}

type agentStepModel struct {
	ID             int64     `gorm:"column:id;primaryKey;autoIncrement"`
	RunID          string    `gorm:"column:run_id;not null"`
	StepNo         int       `gorm:"column:step_no;not null"`
	StepType       string    `gorm:"column:step_type;not null"`
	ToolName       string    `gorm:"column:tool_name;not null"`
	ToolCallID     string    `gorm:"column:tool_call_id;not null"`
	ToolArgs       string    `gorm:"column:tool_args;not null"`
	ToolOutput     string    `gorm:"column:tool_output;not null"`
	IdempotencyKey string    `gorm:"column:idempotency_key;not null"`
	Content        string    `gorm:"column:content;not null"`
	TokensUsed     int       `gorm:"column:tokens_used;not null"`
	LatencyMs      int64     `gorm:"column:latency_ms;not null"`
	CreatedAt      time.Time `gorm:"column:created_at;autoCreateTime"`
}

func (agentStepModel) TableName() string { return "agent_steps" }

func (m agentStepModel) toDomain() domain.AgentStep {
	return domain.AgentStep{
		ID:             m.ID,
		RunID:          m.RunID,
		StepNo:         m.StepNo,
		StepType:       domain.StepType(m.StepType),
		ToolName:       m.ToolName,
		ToolCallID:     m.ToolCallID,
		ToolArgs:       m.ToolArgs,
		ToolOutput:     m.ToolOutput,
		IdempotencyKey: m.IdempotencyKey,
		Content:        m.Content,
		TokensUsed:     m.TokensUsed,
		LatencyMs:      m.LatencyMs,
		CreatedAt:      m.CreatedAt,
	}
}

type supportTicketModel struct {
	ID             string    `gorm:"column:id;primaryKey"`
	TenantID       string    `gorm:"column:tenant_id;not null"`
	IdempotencyKey string    `gorm:"column:idempotency_key;not null;uniqueIndex"`
	Title          string    `gorm:"column:title;not null"`
	Severity       string    `gorm:"column:severity;not null"`
	Description    string    `gorm:"column:description;not null"`
	CreatedAt      time.Time `gorm:"column:created_at;autoCreateTime"`
}

func (supportTicketModel) TableName() string { return "agent_support_tickets" }

func (m supportTicketModel) toDomain() domain.SupportTicket {
	return domain.SupportTicket{
		ID:             m.ID,
		TenantID:       m.TenantID,
		IdempotencyKey: m.IdempotencyKey,
		Title:          m.Title,
		Severity:       m.Severity,
		Description:    m.Description,
		CreatedAt:      m.CreatedAt,
	}
}

// AgentRepo 实现 domain.AgentRepository（含乐观锁 CAS、租约防双跑与步骤幂等落库）。
type AgentRepo struct {
	db *gorm.DB
}

var _ domain.AgentRepository = (*AgentRepo)(nil)

func NewAgentRepo(db *gorm.DB) *AgentRepo {
	return &AgentRepo{db: db}
}

func (r *AgentRepo) CreateRun(ctx context.Context, run domain.AgentRun) (domain.AgentRun, error) {
	now := time.Now().UTC()
	po := agentRunModel{
		ID:              run.ID,
		TenantID:        run.TenantID,
		APIKeyID:        run.APIKeyID,
		Goal:            run.Goal,
		Model:           run.Model,
		Status:          string(run.Status),
		Version:         1,
		MaxSteps:        run.MaxSteps,
		MaxTotalTokens:  run.MaxTotalTokens,
		TimeoutSec:      run.TimeoutSec,
		CancelRequested: false,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := r.db.WithContext(ctx).Create(&po).Error; err != nil {
		return domain.AgentRun{}, mapErr(err)
	}
	return po.toDomain(), nil
}

func (r *AgentRepo) GetRun(ctx context.Context, tenantID, runID string) (domain.AgentRun, error) {
	var po agentRunModel
	q := r.db.WithContext(ctx).Where("id = ?", runID)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Take(&po).Error; err != nil {
		return domain.AgentRun{}, mapErr(err)
	}
	return po.toDomain(), nil
}

func (r *AgentRepo) GetRunByID(ctx context.Context, runID string) (domain.AgentRun, error) {
	return r.GetRun(ctx, "", runID)
}

func (r *AgentRepo) ListRuns(ctx context.Context, tenantID string, limit int) ([]domain.AgentRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var rows []agentRunModel
	q := r.db.WithContext(ctx).Order("created_at DESC").Limit(limit)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.AgentRun, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// ClaimRunLease 原子抢占 Agent 运行租约：
// 仅当任务处于 PENDING，或者虽为 RUNNING/WAITING_TOOL 但原 Worker 租约已过期时才允许接管，
// 配合 version = version + 1 彻底杜绝多 Worker 并发双跑同一个 Agent！
func (r *AgentRepo) ClaimRunLease(ctx context.Context, runID, workerID string, leaseTTL time.Duration) (domain.AgentRun, error) {
	now := time.Now().UTC()
	exp := now.Add(leaseTTL)

	res := r.db.WithContext(ctx).Exec(`
		UPDATE agent_runs
		SET status = 'RUNNING',
		    lease_owner = ?,
		    lease_expires_at = ?,
		    version = version + 1,
		    updated_at = ?
		WHERE id = ?
		  AND (
		      status = 'PENDING'
		      OR (status IN ('RUNNING', 'WAITING_TOOL') AND (lease_expires_at IS NULL OR lease_expires_at < ?))
		  )
	`, workerID, exp, now, runID, now)
	if res.Error != nil {
		return domain.AgentRun{}, mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		// 区分“记录不存在”与“被其他活跃 Worker 持有租约/已进入终态”
		if _, err := r.GetRunByID(ctx, runID); err != nil {
			return domain.AgentRun{}, err
		}
		return domain.AgentRun{}, domain.ErrOptimisticLock
	}
	return r.GetRunByID(ctx, runID)
}

func (r *AgentRepo) UpdateRunProgress(ctx context.Context, runID string, expectedVersion int64, p domain.AgentRunProgress) (domain.AgentRun, error) {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":               string(p.Status),
		"lease_owner":          p.LeaseOwner,
		"lease_expires_at":     p.LeaseExpiresAt,
		"current_step":         p.CurrentStep,
		"total_tokens":         p.TotalTokens,
		"total_cost_micro_usd": p.TotalCostMicroUSD,
		"final_answer":         p.FinalAnswer,
		"error_message":        p.ErrorMessage,
		"finished_at":          p.FinishedAt,
		"version":              gorm.Expr("version + 1"),
		"updated_at":           now,
	}

	res := r.db.WithContext(ctx).
		Model(&agentRunModel{}).
		Where("id = ? AND version = ?", runID, expectedVersion).
		Updates(updates)
	if res.Error != nil {
		return domain.AgentRun{}, mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return domain.AgentRun{}, domain.ErrOptimisticLock
	}
	return r.GetRunByID(ctx, runID)
}

func (r *AgentRepo) RequestCancel(ctx context.Context, tenantID, runID string) (domain.AgentRun, error) {
	now := time.Now().UTC()
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var po agentRunModel
		if err := tx.Where("id = ? AND tenant_id = ?", runID, tenantID).Take(&po).Error; err != nil {
			return mapErr(err)
		}
		if domain.AgentStatus(po.Status).IsTerminal() {
			return nil
		}
		updates := map[string]any{
			"cancel_requested": true,
			"updated_at":       now,
		}
		if domain.AgentStatus(po.Status) == domain.AgentStatusPending {
			updates["status"] = string(domain.AgentStatusCancelled)
			updates["error_message"] = "cancelled before worker start"
			updates["finished_at"] = now
			updates["version"] = gorm.Expr("version + 1")
		}
		return mapErr(tx.Model(&agentRunModel{}).Where("id = ?", runID).Updates(updates).Error)
	})
	if err != nil {
		return domain.AgentRun{}, err
	}
	return r.GetRun(ctx, tenantID, runID)
}

func (r *AgentRepo) FindExpiredLeaseRuns(ctx context.Context, now time.Time, limit int) ([]domain.AgentRun, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []agentRunModel
	err := r.db.WithContext(ctx).
		Where("status IN ? AND lease_expires_at IS NOT NULL AND lease_expires_at < ?",
			[]string{string(domain.AgentStatusRunning), string(domain.AgentStatusWaitingTool)}, now).
		Order("lease_expires_at ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.AgentRun, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

func (r *AgentRepo) AppendStep(ctx context.Context, step domain.AgentStep) (domain.AgentStep, error) {
	now := step.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	po := agentStepModel{
		RunID:          step.RunID,
		StepNo:         step.StepNo,
		StepType:       string(step.StepType),
		ToolName:       step.ToolName,
		ToolCallID:     step.ToolCallID,
		ToolArgs:       step.ToolArgs,
		ToolOutput:     step.ToolOutput,
		IdempotencyKey: step.IdempotencyKey,
		Content:        step.Content,
		TokensUsed:     step.TokensUsed,
		LatencyMs:      step.LatencyMs,
		CreatedAt:      now,
	}

	if err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "run_id"}, {Name: "step_no"}},
			DoNothing: true,
		}).
		Create(&po).Error; err != nil {
		return domain.AgentStep{}, mapErr(err)
	}

	var saved agentStepModel
	if err := r.db.WithContext(ctx).
		Where("run_id = ? AND step_no = ?", step.RunID, step.StepNo).
		Take(&saved).Error; err != nil {
		return domain.AgentStep{}, mapErr(err)
	}
	return saved.toDomain(), nil
}

func (r *AgentRepo) ListSteps(ctx context.Context, runID string, afterStepNo int) ([]domain.AgentStep, error) {
	var rows []agentStepModel
	if err := r.db.WithContext(ctx).
		Where("run_id = ? AND step_no > ?", runID, afterStepNo).
		Order("step_no ASC").
		Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.AgentStep, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

func (r *AgentRepo) CreateTicketIdempotent(ctx context.Context, ticket domain.SupportTicket) (domain.SupportTicket, bool, error) {
	po := supportTicketModel{
		ID:             ticket.ID,
		TenantID:       ticket.TenantID,
		IdempotencyKey: ticket.IdempotencyKey,
		Title:          ticket.Title,
		Severity:       ticket.Severity,
		Description:    ticket.Description,
		CreatedAt:      time.Now().UTC(),
	}
	res := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "idempotency_key"}},
			DoNothing: true,
		}).
		Create(&po)
	if res.Error != nil {
		return domain.SupportTicket{}, false, mapErr(res.Error)
	}
	if res.RowsAffected > 0 {
		return po.toDomain(), true, nil
	}

	var existing supportTicketModel
	if err := r.db.WithContext(ctx).
		Where("idempotency_key = ?", ticket.IdempotencyKey).
		Take(&existing).Error; err != nil {
		return domain.SupportTicket{}, false, mapErr(err)
	}
	return existing.toDomain(), false, nil
}

func (r *AgentRepo) ListTickets(ctx context.Context, tenantID string, limit int) ([]domain.SupportTicket, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var rows []supportTicketModel
	q := r.db.WithContext(ctx).Order("created_at DESC").Limit(limit)
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	out := make([]domain.SupportTicket, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}
