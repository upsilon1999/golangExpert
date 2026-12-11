package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/telemetry"
	"github.com/google/uuid"
)

const agentSystemPrompt = `You are AetherGate Enterprise Assistant.
Follow these strict engineering rules:
1. Use search_knowledge_base first when answering questions about internal docs, architecture, or error codes.
2. Use calculator for arithmetic or cost estimation rather than guessing numbers.
3. Cite document titles and sections from retrieved tool outputs clearly.
4. Keep final answers concise, factual, and grounded in tool observations.`

// LLMClient 抽象 Agent 状态机调用大模型的契约（生产为 gateway.UpstreamClient，单测可注入 Mock）。
type LLMClient interface {
	ChatCompletion(ctx context.Context, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error)
}

// EngineConfig 控制 Agent 状态机租约与四维硬熔断默认阈值。
type EngineConfig struct {
	WorkerID               string
	LeaseTTL               time.Duration
	ToolTimeout            time.Duration
	MaxToolOutputRunes     int
	MaxConsecutiveSameCall int
}

// SubmitRunRequest 是提交异步 Agent 运行实例的入参契约。
type SubmitRunRequest struct {
	Goal           string `json:"goal"`
	Model          string `json:"model,omitempty"`
	MaxSteps       int    `json:"max_steps,omitempty"`
	MaxTotalTokens int    `json:"max_total_tokens,omitempty"`
	TimeoutSec     int    `json:"timeout_sec,omitempty"`
}

// Engine 实现生产级持久化异步 Agent 状态机（乐观锁 + 租约续期 + 断点续跑 + 四维熔断 + SSE 进度订阅）。
type Engine struct {
	repo     domain.AgentRepository
	queue    domain.TaskQueue
	notifier domain.ProgressNotifier
	llm      LLMClient
	tools    *Registry
	metrics  *telemetry.Metrics
	log      *slog.Logger
	cfg      EngineConfig
}

func NewEngine(
	repo domain.AgentRepository,
	queue domain.TaskQueue,
	notifier domain.ProgressNotifier,
	llm LLMClient,
	tools *Registry,
	metrics *telemetry.Metrics,
	log *slog.Logger,
	cfg EngineConfig,
) *Engine {
	if log == nil {
		log = slog.Default()
	}
	if cfg.WorkerID == "" {
		cfg.WorkerID = "worker-" + uuid.NewString()[:8]
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 30 * time.Second
	}
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = 10 * time.Second
	}
	if cfg.MaxToolOutputRunes <= 0 {
		cfg.MaxToolOutputRunes = 2000
	}
	if cfg.MaxConsecutiveSameCall <= 0 {
		cfg.MaxConsecutiveSameCall = 2
	}
	return &Engine{
		repo:     repo,
		queue:    queue,
		notifier: notifier,
		llm:      llm,
		tools:    tools,
		metrics:  metrics,
		log:      log,
		cfg:      cfg,
	}
}

// SubmitRun 持久化创建 PENDING 运行单并投入高优 critical 异步队列，HTTP 接口秒回 202 Accepted。
func (e *Engine) SubmitRun(ctx context.Context, tenantID string, apiKeyID int64, req SubmitRunRequest) (domain.AgentRun, error) {
	goal := strings.TrimSpace(req.Goal)
	if tenantID == "" {
		return domain.AgentRun{}, fmt.Errorf("%w: tenant_id is required", domain.ErrInvalidArgument)
	}
	if goal == "" {
		return domain.AgentRun{}, fmt.Errorf("%w: goal is required", domain.ErrInvalidArgument)
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = "gpt-4o-mini"
	}

	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 6
	}
	if maxSteps > 20 {
		maxSteps = 20
	}

	maxTokens := req.MaxTotalTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	if maxTokens < 100 {
		maxTokens = 100
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 120
	}
	if timeoutSec < 5 {
		timeoutSec = 5
	}
	if timeoutSec > 600 {
		timeoutSec = 600
	}

	run := domain.AgentRun{
		ID:             "run-" + uuid.NewString()[:12],
		TenantID:       tenantID,
		APIKeyID:       apiKeyID,
		Goal:           goal,
		Model:          model,
		Status:         domain.AgentStatusPending,
		MaxSteps:       maxSteps,
		MaxTotalTokens: maxTokens,
		TimeoutSec:     timeoutSec,
	}

	created, err := e.repo.CreateRun(ctx, run)
	if err != nil {
		return domain.AgentRun{}, err
	}

	if e.queue != nil {
		payload, _ := json.Marshal(domain.AgentRunPayload{
			TenantID: created.TenantID,
			RunID:    created.ID,
		})
		_, qErr := e.queue.Enqueue(ctx, domain.TaskEnvelope{
			ID:         "task-agent-" + created.ID,
			Type:       domain.TaskTypeAgentRun,
			Priority:   domain.PriorityCritical,
			UniqueKey:  "agent:run:" + created.ID,
			Payload:    payload,
			MaxRetries: 3,
			EnqueuedAt: time.Now().UTC(),
		}, 2*time.Minute)
		if qErr != nil {
			now := time.Now().UTC()
			_, _ = e.repo.UpdateRunProgress(ctx, created.ID, created.Version, domain.AgentRunProgress{
				Status:       domain.AgentStatusFailed,
				ErrorMessage: "enqueue failed: " + qErr.Error(),
				FinishedAt:   &now,
			})
			return created, fmt.Errorf("enqueue agent run: %w", qErr)
		}
	}

	return created, nil
}

func (e *Engine) GetRun(ctx context.Context, tenantID, runID string) (domain.AgentRun, []domain.AgentStep, error) {
	run, err := e.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return domain.AgentRun{}, nil, err
	}
	steps, err := e.repo.ListSteps(ctx, runID, 0)
	if err != nil {
		return domain.AgentRun{}, nil, err
	}
	return run, steps, nil
}

func (e *Engine) ListRuns(ctx context.Context, tenantID string, limit int) ([]domain.AgentRun, error) {
	return e.repo.ListRuns(ctx, tenantID, limit)
}

func (e *Engine) ListTickets(ctx context.Context, tenantID string, limit int) ([]domain.SupportTicket, error) {
	return e.repo.ListTickets(ctx, tenantID, limit)
}

func (e *Engine) CancelRun(ctx context.Context, tenantID, runID string) (domain.AgentRun, error) {
	run, err := e.repo.RequestCancel(ctx, tenantID, runID)
	if err != nil {
		return domain.AgentRun{}, err
	}
	e.publishNotice(ctx, run.ID, run.CurrentStep, run.Status)
	return run, nil
}

// RecoverExpiredRuns 巡检因 Worker OOMKill / 断电导致租约过期的孤儿任务并重新投入队列，实现断点续跑！
func (e *Engine) RecoverExpiredRuns(ctx context.Context) (int, error) {
	expired, err := e.repo.FindExpiredLeaseRuns(ctx, time.Now().UTC(), 20)
	if err != nil {
		return 0, err
	}
	recovered := 0
	for _, run := range expired {
		if e.queue == nil {
			continue
		}
		payload, _ := json.Marshal(domain.AgentRunPayload{
			TenantID: run.TenantID,
			RunID:    run.ID,
		})
		enq, err := e.queue.Enqueue(ctx, domain.TaskEnvelope{
			ID:         fmt.Sprintf("task-recover-%s-v%d", run.ID, run.Version),
			Type:       domain.TaskTypeAgentRun,
			Priority:   domain.PriorityCritical,
			UniqueKey:  fmt.Sprintf("agent:recover:%s:v%d", run.ID, run.Version),
			Payload:    payload,
			MaxRetries: 3,
			EnqueuedAt: time.Now().UTC(),
		}, 30*time.Second)
		if err == nil && enq {
			recovered++
			e.log.Warn("re-enqueued expired-lease agent run for crash recovery",
				"run_id", run.ID, "last_owner", run.LeaseOwner, "current_step", run.CurrentStep)
		}
	}
	return recovered, nil
}

// ExecuteRun 是 Worker 执行持久化 Agent 状态机的核心主循环：
// 支持乐观锁租约抢占、从已有 agent_steps 重建对话历史断点续跑、四维硬熔断与协作式取消。
func (e *Engine) ExecuteRun(ctx context.Context, runID string) error {
	// 1. 原子抢占租约（防止两个 Worker 并发双跑同一个 Agent）
	run, err := e.repo.ClaimRunLease(ctx, runID, e.cfg.WorkerID, e.cfg.LeaseTTL)
	if err != nil {
		if errors.Is(err, domain.ErrOptimisticLock) || errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		return err
	}

	e.publishNotice(ctx, run.ID, run.CurrentStep, run.Status)

	// 2. 断点续跑重建（Crash Recovery）：从 PostgreSQL 既有检查点还原完整对话上下文，绝不重跑已完成步骤！
	priorSteps, err := e.repo.ListSteps(ctx, run.ID, 0)
	if err != nil {
		return err
	}
	messages, stepNo, llmTurns, lastCallSig, consecutiveSame := reconstructConversation(run, priorSteps)

	// 若上次崩溃恰好发生在“tool_call 已落盘但 tool_result 尚未落盘”的瞬间，先补执行那个悬空工具调用（依赖确定性幂等键防副作用重复！）
	if pendingCall := findUnfinishedToolCall(priorSteps); pendingCall != nil {
		if run, stepNo, err = e.executeAndRecordToolCall(ctx, run, stepNo, *pendingCall, &messages); err != nil {
			return err
		}
	}

	// 3. 绑定整任务墙钟超时边界（维度 3：RunTimeout）
	runCtx, runCancel := context.WithTimeout(ctx, time.Duration(run.TimeoutSec)*time.Second)
	defer runCancel()

	toolDefs := e.tools.Definitions()

	for {
		// 3a. 检查任务超时或 Worker 停机
		if runCtx.Err() != nil {
			if ctx.Err() != nil {
				// Worker 进程正在优雅退出：保留状态与租约过期自动接管，不误判为业务失败！
				return ctx.Err()
			}
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusTimeout, "", "agent run exceeded timeout_sec")
		}

		// 3b. 协作式取消检查
		latest, reloadErr := e.repo.GetRunByID(runCtx, run.ID)
		if reloadErr == nil {
			if latest.Status.IsTerminal() {
				return nil
			}
			if latest.CancelRequested {
				return e.finishTerminal(context.WithoutCancel(ctx), latest, stepNo, domain.AgentStatusCancelled, "", "cancelled by user request")
			}
			run = latest
		}

		// 3c. 四维熔断维度 1：最大步数上限（MaxSteps）
		if llmTurns >= run.MaxSteps {
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusFailed, "",
				fmt.Sprintf("circuit breaker tripped: max_steps (%d) exceeded", run.MaxSteps))
		}

		// 3d. 四维熔断维度 2（调用前检查）：Token 累计预算红线（防 O(N^2) 账单爆炸）
		if run.TotalTokens >= run.MaxTotalTokens {
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusFailed, "",
				fmt.Sprintf("circuit breaker tripped: max_total_tokens (%d) exceeded (used=%d)", run.MaxTotalTokens, run.TotalTokens))
		}

		// 4. 发起单步 LLM 推理
		llmTurns++
		callRes, callErr := e.llm.ChatCompletion(runCtx, domain.ChatCompletionRequest{
			Model:    run.Model,
			Messages: messages,
			Tools:    toolDefs,
		})
		if callErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(callErr, context.DeadlineExceeded) || runCtx.Err() != nil {
				return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusTimeout, "", "llm call timed out: "+callErr.Error())
			}
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusFailed, "", "llm call failed: "+callErr.Error())
		}

		turnTokens := 0
		if callRes.Response.Usage != nil {
			turnTokens = callRes.Response.Usage.TotalTokens
		}
		if turnTokens <= 0 {
			turnTokens = domain.EstimateTokens(callRes.Response.Choices[0].Message.Content)
		}
		run.TotalTokens += turnTokens
		run.TotalCostMicroUSD += callRes.CostMicroUSD

		assistantMsg := callRes.Response.Choices[0].Message

		// 4b. 四维熔断维度 2（调用后立即二次核验）：若本轮消耗已经击穿预算，立刻拦截后续工具执行！
		if run.TotalTokens > run.MaxTotalTokens {
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusFailed, "",
				fmt.Sprintf("circuit breaker tripped after LLM turn: total_tokens (%d) exceeded budget (%d)", run.TotalTokens, run.MaxTotalTokens))
		}

		// 5. 收敛分支：模型未请求工具调用，输出最终回答并落盘 COMPLETED！
		if len(assistantMsg.ToolCalls) == 0 {
			stepNo++
			_, _ = e.repo.AppendStep(context.WithoutCancel(ctx), domain.AgentStep{
				RunID:      run.ID,
				StepNo:     stepNo,
				StepType:   domain.StepTypeFinalAnswer,
				Content:    assistantMsg.Content,
				TokensUsed: turnTokens,
				LatencyMs:  callRes.LatencyMs,
			})
			if e.metrics != nil {
				e.metrics.AgentStepsTotal.WithLabelValues(string(domain.StepTypeFinalAnswer)).Inc()
			}
			return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusCompleted, assistantMsg.Content, "")
		}

		// 6. 工具调用分支：执行四维熔断维度 4（连续相同参数死循环检测）
		messages = append(messages, assistantMsg)
		for idx, tc := range assistantMsg.ToolCalls {
			sig := canonicalCallSignature(tc.Function.Name, tc.Function.Arguments)
			if sig == lastCallSig {
				consecutiveSame++
			} else {
				lastCallSig = sig
				consecutiveSame = 1
			}
			if consecutiveSame >= e.cfg.MaxConsecutiveSameCall {
				return e.finishTerminal(context.WithoutCancel(ctx), run, stepNo, domain.AgentStatusFailed, "",
					fmt.Sprintf("circuit breaker tripped: repeated identical tool call (%s) detected %d times", tc.Function.Name, consecutiveSame))
			}

			// 6a. 持久化 tool_call 检查点并进入 WAITING_TOOL 状态（同时续期租约）
			stepNo++
			callStepTokens := 0
			callLatency := int64(0)
			if idx == 0 {
				callStepTokens = turnTokens
				callLatency = callRes.LatencyMs
			}
			idemKey := fmt.Sprintf("%s:step-%d:%s", run.ID, stepNo, tc.Function.Name)
			callStep, err := e.repo.AppendStep(runCtx, domain.AgentStep{
				RunID:          run.ID,
				StepNo:         stepNo,
				StepType:       domain.StepTypeToolCall,
				ToolName:       tc.Function.Name,
				ToolCallID:     tc.ID,
				ToolArgs:       tc.Function.Arguments,
				IdempotencyKey: idemKey,
				Content:        assistantMsg.Content,
				TokensUsed:     callStepTokens,
				LatencyMs:      callLatency,
			})
			if err != nil {
				return err
			}
			if e.metrics != nil {
				e.metrics.AgentStepsTotal.WithLabelValues(string(domain.StepTypeToolCall)).Inc()
			}

			leaseExp := time.Now().UTC().Add(e.cfg.LeaseTTL)
			run, err = e.repo.UpdateRunProgress(runCtx, run.ID, run.Version, domain.AgentRunProgress{
				Status:            domain.AgentStatusWaitingTool,
				LeaseOwner:        e.cfg.WorkerID,
				LeaseExpiresAt:    &leaseExp,
				CurrentStep:       stepNo,
				TotalTokens:       run.TotalTokens,
				TotalCostMicroUSD: run.TotalCostMicroUSD,
			})
			if err != nil {
				return err
			}
			e.publishNotice(ctx, run.ID, stepNo, run.Status)

			// 6b. 安全执行工具并持久化 tool_result 检查点，再切回 RUNNING
			run, stepNo, err = e.executeAndRecordToolCall(runCtx, run, stepNo, callStep, &messages)
			if err != nil {
				return err
			}
		}
	}
}

func (e *Engine) executeAndRecordToolCall(
	ctx context.Context,
	run domain.AgentRun,
	stepNo int,
	callStep domain.AgentStep,
	messages *[]domain.ChatMessage,
) (domain.AgentRun, int, error) {
	tctx := ToolContext{
		TenantID:       run.TenantID,
		RunID:          run.ID,
		StepNo:         callStep.StepNo,
		IdempotencyKey: callStep.IdempotencyKey,
	}

	toolOut, dur, toolErr := e.tools.Execute(
		ctx,
		tctx,
		callStep.ToolName,
		callStep.ToolArgs,
		e.cfg.ToolTimeout,
		e.cfg.MaxToolOutputRunes,
	)
	if toolErr != nil {
		// 架构师洞察：“工具报错本身也是 Observation”——喂回 LLM 让其自我修正或优雅降级，不直接粗暴杀掉整个 Agent！
		errPayload, _ := json.Marshal(map[string]string{
			"tool_error": toolErr.Error(),
			"tool_name":  callStep.ToolName,
		})
		toolOut = string(errPayload)
	}

	stepNo++
	_, err := e.repo.AppendStep(ctx, domain.AgentStep{
		RunID:          run.ID,
		StepNo:         stepNo,
		StepType:       domain.StepTypeToolResult,
		ToolName:       callStep.ToolName,
		ToolCallID:     callStep.ToolCallID,
		ToolOutput:     toolOut,
		IdempotencyKey: callStep.IdempotencyKey,
		LatencyMs:      dur.Milliseconds(),
	})
	if err != nil {
		return run, stepNo, err
	}
	if e.metrics != nil {
		e.metrics.AgentStepsTotal.WithLabelValues(string(domain.StepTypeToolResult)).Inc()
	}

	*messages = append(*messages, domain.ChatMessage{
		Role:       "tool",
		Name:       callStep.ToolName,
		ToolCallID: callStep.ToolCallID,
		Content:    toolOut,
	})

	leaseExp := time.Now().UTC().Add(e.cfg.LeaseTTL)
	updated, err := e.repo.UpdateRunProgress(ctx, run.ID, run.Version, domain.AgentRunProgress{
		Status:            domain.AgentStatusRunning,
		LeaseOwner:        e.cfg.WorkerID,
		LeaseExpiresAt:    &leaseExp,
		CurrentStep:       stepNo,
		TotalTokens:       run.TotalTokens,
		TotalCostMicroUSD: run.TotalCostMicroUSD,
	})
	if err != nil {
		return run, stepNo, err
	}
	e.publishNotice(ctx, updated.ID, stepNo, updated.Status)
	return updated, stepNo, nil
}

func (e *Engine) finishTerminal(
	ctx context.Context,
	run domain.AgentRun,
	stepNo int,
	status domain.AgentStatus,
	finalAnswer string,
	errMsg string,
) error {
	if status != domain.AgentStatusCompleted && errMsg != "" {
		stepNo++
		_, _ = e.repo.AppendStep(ctx, domain.AgentStep{
			RunID:    run.ID,
			StepNo:   stepNo,
			StepType: domain.StepTypeError,
			Content:  errMsg,
		})
		if e.metrics != nil {
			e.metrics.AgentStepsTotal.WithLabelValues(string(domain.StepTypeError)).Inc()
		}
	}

	now := time.Now().UTC()
	updated, err := e.repo.UpdateRunProgress(ctx, run.ID, run.Version, domain.AgentRunProgress{
		Status:            status,
		LeaseOwner:        "",
		LeaseExpiresAt:    nil,
		CurrentStep:       stepNo,
		TotalTokens:       run.TotalTokens,
		TotalCostMicroUSD: run.TotalCostMicroUSD,
		FinalAnswer:       finalAnswer,
		ErrorMessage:      errMsg,
		FinishedAt:        &now,
	})
	if err != nil {
		if errors.Is(err, domain.ErrOptimisticLock) {
			return nil
		}
		return err
	}
	if e.metrics != nil {
		e.metrics.AgentRunsTotal.WithLabelValues(string(status)).Inc()
	}
	e.publishNotice(ctx, updated.ID, stepNo, status)
	return nil
}

func (e *Engine) publishNotice(ctx context.Context, runID string, stepNo int, status domain.AgentStatus) {
	if e.notifier == nil {
		return
	}
	_ = e.notifier.Publish(ctx, domain.AgentProgressNotice{
		RunID:  runID,
		StepNo: stepNo,
		Status: status,
	})
}

// StreamRunEvents 提供支持“历史步骤回放 + Last-Event-ID 断点续订 + 实时增量推送 + 心跳保活”的生产级 SSE 接口。
func (e *Engine) StreamRunEvents(ctx context.Context, w http.ResponseWriter, tenantID, runID string, afterStepNo int) error {
	run, err := e.repo.GetRun(ctx, tenantID, runID)
	if err != nil {
		return err
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	// 关键竞态防御：必须“先订阅通知通道，再查数据库回放历史”，防止查库与订阅之间漏掉任何一步！
	var noticeCh <-chan domain.AgentProgressNotice
	cleanup := func() {}
	if e.notifier != nil {
		noticeCh, cleanup = e.notifier.Subscribe(ctx, runID)
	}
	defer cleanup()

	cursor := afterStepNo
	flushNewSteps := func() (domain.AgentRun, bool, error) {
		steps, sErr := e.repo.ListSteps(ctx, runID, cursor)
		if sErr != nil {
			return domain.AgentRun{}, false, sErr
		}
		for _, st := range steps {
			raw, _ := json.Marshal(st)
			if _, wErr := fmt.Fprintf(w, "id: %d\nevent: step\ndata: %s\n\n", st.StepNo, raw); wErr != nil {
				return domain.AgentRun{}, false, wErr
			}
			_ = rc.Flush()
			cursor = st.StepNo
		}
		latest, rErr := e.repo.GetRun(ctx, tenantID, runID)
		if rErr != nil {
			return domain.AgentRun{}, false, rErr
		}
		if latest.Status.IsTerminal() {
			raw, _ := json.Marshal(latest)
			_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", raw)
			_ = rc.Flush()
			return latest, true, nil
		}
		return latest, false, nil
	}

	// 初始快照与历史检查点回放
	runRaw, _ := json.Marshal(run)
	_, _ = fmt.Fprintf(w, "event: status\ndata: %s\n\n", runRaw)
	_ = rc.Flush()

	if _, done, err := flushNewSteps(); err != nil || done {
		return err
	}

	pollTicker := time.NewTicker(400 * time.Millisecond)
	defer pollTicker.Stop()
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-noticeCh:
			if !ok {
				noticeCh = nil
			}
			if _, done, err := flushNewSteps(); err != nil || done {
				return err
			}
		case <-pollTicker.C:
			if _, done, err := flushNewSteps(); err != nil || done {
				return err
			}
		case <-heartbeatTicker.C:
			if _, wErr := fmt.Fprintf(w, ": keep-alive\n\n"); wErr != nil {
				return wErr
			}
			_ = rc.Flush()
		}
	}
}

// reconstructConversation 从持久化 agent_steps 检查点重建发给 LLM 的完整历史消息，支撑无损断点续跑。
func reconstructConversation(run domain.AgentRun, steps []domain.AgentStep) (
	messages []domain.ChatMessage,
	lastStepNo int,
	llmTurns int,
	lastCallSig string,
	consecutiveSame int,
) {
	messages = []domain.ChatMessage{
		{Role: "system", Content: agentSystemPrompt},
		{Role: "user", Content: run.Goal},
	}

	for _, st := range steps {
		if st.StepNo > lastStepNo {
			lastStepNo = st.StepNo
		}
		switch st.StepType {
		case domain.StepTypeToolCall:
			llmTurns++
			messages = append(messages, domain.ChatMessage{
				Role:    "assistant",
				Content: st.Content,
				ToolCalls: []domain.ToolCall{
					{
						ID:   st.ToolCallID,
						Type: "function",
						Function: domain.ToolCallFunction{
							Name:      st.ToolName,
							Arguments: st.ToolArgs,
						},
					},
				},
			})
			sig := canonicalCallSignature(st.ToolName, st.ToolArgs)
			if sig == lastCallSig {
				consecutiveSame++
			} else {
				lastCallSig = sig
				consecutiveSame = 1
			}
		case domain.StepTypeToolResult:
			messages = append(messages, domain.ChatMessage{
				Role:       "tool",
				Name:       st.ToolName,
				ToolCallID: st.ToolCallID,
				Content:    st.ToolOutput,
			})
		}
	}
	return messages, lastStepNo, llmTurns, lastCallSig, consecutiveSame
}

// findUnfinishedToolCall 检测崩溃是否发生在“tool_call 已写入而对应 tool_result 未写入”的窗口。
func findUnfinishedToolCall(steps []domain.AgentStep) *domain.AgentStep {
	if len(steps) == 0 {
		return nil
	}
	last := steps[len(steps)-1]
	if last.StepType == domain.StepTypeToolCall {
		return &last
	}
	return nil
}

func canonicalCallSignature(name, args string) string {
	trimmed := strings.TrimSpace(args)
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		if canon, err := json.Marshal(v); err == nil {
			return name + "|" + string(canon)
		}
	}
	return name + "|" + trimmed
}
