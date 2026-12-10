package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Engine 实现带持久化检查点、四维硬熔断、确定性副作用幂等键与 SSE 进度广播的生产级 Agent 状态机。
type Engine struct {
	WorkerID string
	Store    Store
	LLM      LLMClient
	Tools    *ToolRegistry
	Broker   *ProgressBroker
	Policy   BudgetPolicy

	// FaultInjectCrashAfterStep 仅用于故障注入实验：当完成第 N 步落盘后立即返回 ErrWorkerCrashed，
	// 模拟 Worker 突然被 OOMKill / 节点断电，验证新 Worker 能否精确从 N+1 步断点续跑。
	FaultInjectCrashAfterStep int
	// FaultInjectCrashBeforeCheckpointStep 模拟更隐蔽的故障窗：工具刚执行完（如工单已建），
	// 但还没来得及把 Step 写入数据库，Worker 就崩溃了——用来验证幂等键防重复副作用！
	FaultInjectCrashBeforeCheckpointStep int
}

// ProcessRun 接管并驱动一个已抢占（RUNNING）的 AgentRun 直到进入终态（COMPLETED/FAILED/TIMEOUT/CANCELLED）。
func (e *Engine) ProcessRun(ctx context.Context, run *AgentRun) error {
	if e.Policy.MaxSteps <= 0 {
		e.Policy = DefaultBudgetPolicy()
	}

	runCtx, cancel := context.WithTimeout(ctx, e.Policy.RunTimeout)
	defer cancel()

	// 1. 断点恢复核心：从数据库加载已持久化的全部历史检查点，100% 确定性重建对话上下文！
	existingSteps, err := e.Store.ListSteps(runCtx, run.ID)
	if err != nil {
		return err
	}
	messages := rebuildMessages(run.Goal, existingSteps)
	lastSig, consecutiveSame := rebuildLoopTracker(existingSteps)

	e.publish(run.ID, StatusRunning, run.CurrentStep, StepSystemNotice,
		fmt.Sprintf("worker=%s 开始执行（从已完成第 %d 步继续）", e.WorkerID, len(existingSteps)))

	for {
		// 闸门 A：检查整任务墙钟超时或外部 ctx 取消
		if err := runCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return e.terminate(run, StatusTimeout, ErrRunTimeout)
			}
			return e.terminate(run, StatusCancelled, ErrRunCancelled)
		}

		// 闸门 B：协作式取消检查（用户在前端点了“停止生成”，API 已将 DB cancel_requested=true）
		cancelled, err := e.Store.IsCancelRequested(runCtx, run.ID)
		if err != nil {
			return err
		}
		if cancelled {
			return e.terminate(run, StatusCancelled, ErrRunCancelled)
		}

		nextStepNo := len(existingSteps) + 1

		// 闸门 C：最大步数硬熔断（防模型陷入永无止境的探索循环）
		if nextStepNo > e.Policy.MaxSteps {
			return e.terminate(run, StatusFailed, fmt.Errorf("%w (limit=%d)", ErrMaxStepsExceeded, e.Policy.MaxSteps))
		}

		// 闸门 D：累计 Token 总预算硬熔断（防 O(N^2) 上下文膨胀烧穿信用卡）
		if run.TotalTokens() >= e.Policy.MaxTotalTokens {
			return e.terminate(run, StatusFailed, fmt.Errorf("%w (used=%d, limit=%d)",
				ErrTokenBudgetExceeded, run.TotalTokens(), e.Policy.MaxTotalTokens))
		}

		stepStart := time.Now()

		// 2. 调用 LLM 决策下一步（要么调用工具，要么输出最终答案）
		resp, err := e.LLM.Chat(runCtx, messages, e.Tools.Definitions())
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return e.terminate(run, StatusTimeout, ErrRunTimeout)
			}
			if errors.Is(err, context.Canceled) {
				return e.terminate(run, StatusCancelled, ErrRunCancelled)
			}
			return e.terminate(run, StatusFailed, fmt.Errorf("llm chat failed: %w", err))
		}

		// 累加本次 LLM 调用 Token，并在执行工具前先复核是否已经超支预算
		run.TotalPromptTokens += resp.PromptTokens
		run.TotalCompletionTokens += resp.CompletionTokens
		if run.TotalTokens() > e.Policy.MaxTotalTokens {
			return e.terminate(run, StatusFailed, fmt.Errorf("%w (used=%d, limit=%d)",
				ErrTokenBudgetExceeded, run.TotalTokens(), e.Policy.MaxTotalTokens))
		}

		// 3. 分支一：LLM 决定结束循环，输出最终回答
		if len(resp.ToolCalls) == 0 {
			finalStep := AgentStep{
				RunID:            run.ID,
				StepNo:           nextStepNo,
				Type:             StepFinalAnswer,
				Thought:          resp.Thought,
				Output:           resp.Content,
				PromptTokens:     resp.PromptTokens,
				CompletionTokens: resp.CompletionTokens,
				DurationMs:       time.Since(stepStart).Milliseconds(),
				CreatedAt:        time.Now(),
			}
			run.Status = StatusCompleted
			run.CurrentStep = nextStepNo
			run.FinalAnswer = resp.Content
			if err := e.Store.SaveStepAndAdvanceRun(runCtx, run, &finalStep); err != nil {
				return err
			}
			e.publish(run.ID, StatusCompleted, nextStepNo, StepFinalAnswer, "任务完成，已生成最终回答")
			return nil
		}

		// 4. 分支二：LLM 输出了工具调用意图（本教学状态机按单步单工具串行落盘以保持检查点最清晰）
		tc := resp.ToolCalls[0]
		sig := tc.Name + ":" + strings.TrimSpace(string(tc.Arguments))
		if sig == lastSig {
			consecutiveSame++
		} else {
			lastSig = sig
			consecutiveSame = 1
		}
		// 闸门 E：重复相同工具+参数死循环熔断
		if e.Policy.MaxConsecutiveSameCall > 0 && consecutiveSame >= e.Policy.MaxConsecutiveSameCall {
			return e.terminate(run, StatusFailed, fmt.Errorf("%w: %s repeated %d times",
				ErrLoopDetected, tc.Name, consecutiveSame))
		}

		// 将状态切换为 WAITING_TOOL 并刷新租约，方便外部实时观测“当前卡在哪个工具”
		run.Status = StatusWaitingTool
		if err := e.Store.UpdateRunStatus(runCtx, run); err != nil {
			return err
		}
		e.publish(run.ID, StatusWaitingTool, nextStepNo, StepToolCall,
			fmt.Sprintf("准备调用工具 %s(%s)", tc.Name, string(tc.Arguments)))

		// 生成确定性幂等键：同一 Run 的同一个 StepNo 即使崩了重试，传给外部写工具的 Key 100% 相同！
		idempotencyKey := fmt.Sprintf("%s:step-%d:%s", run.ID, nextStepNo, tc.Name)

		toolOut, toolErr := e.Tools.Execute(
			runCtx,
			tc,
			idempotencyKey,
			e.Policy.DefaultToolTimeout,
			e.Policy.MaxToolOutputBytes,
		)

		// 故障注入点 B：模拟“写副作用工具已成功执行，但还没写回数据库检查点就突然断电”
		if e.FaultInjectCrashBeforeCheckpointStep > 0 && nextStepNo == e.FaultInjectCrashBeforeCheckpointStep {
			e.FaultInjectCrashBeforeCheckpointStep = 0 // 仅注入一次，确保接管的新 Worker 正常推进
			return ErrWorkerCrashed
		}

		// 注意：工具执行失败（例如参数校验不通过或单工具超时）不是立刻杀死整个 Agent，
		// 而是作为 Error Observation 反馈给 LLM，让模型有机会修正参数或走降级分支！
		var toolErrMsg string
		if toolErr != nil {
			toolErrMsg = toolErr.Error()
			toolOut = fmt.Sprintf(`{"tool_error":%q}`, toolErrMsg)
		}

		step := AgentStep{
			RunID:            run.ID,
			StepNo:           nextStepNo,
			Type:             StepToolCall,
			Thought:          resp.Thought,
			ToolName:         tc.Name,
			ToolCallID:       tc.ID,
			ToolArgs:         tc.Arguments,
			IdempotencyKey:   idempotencyKey,
			Output:           toolOut,
			ToolError:        toolErrMsg,
			PromptTokens:     resp.PromptTokens,
			CompletionTokens: resp.CompletionTokens,
			DurationMs:       time.Since(stepStart).Milliseconds(),
			CreatedAt:        time.Now(),
		}

		run.Status = StatusRunning
		run.CurrentStep = nextStepNo
		if err := e.Store.SaveStepAndAdvanceRun(runCtx, run, &step); err != nil {
			return err
		}

		existingSteps = append(existingSteps, step)
		messages = appendStepToMessages(messages, step)

		e.publish(run.ID, StatusRunning, nextStepNo, StepToolCall,
			fmt.Sprintf("工具 %s 完成（耗时 %dms，累计 Token=%d）", tc.Name, step.DurationMs, run.TotalTokens()))

		// 故障注入点 A：模拟“完成第 N 步检查点落库后 Worker 瞬间 OOMKill”
		if e.FaultInjectCrashAfterStep > 0 && nextStepNo == e.FaultInjectCrashAfterStep {
			return ErrWorkerCrashed
		}
	}
}

func (e *Engine) terminate(run *AgentRun, status RunStatus, cause error) error {
	run.Status = status
	if cause != nil {
		run.ErrorMessage = cause.Error()
	}
	// 注意：即使上游 runCtx 已经超时/取消，终态落库必须使用独立上下文（类比 Stage 4 03 篇的 WithoutCancel 止损记账）
	if err := e.Store.UpdateRunStatus(context.Background(), run); err != nil {
		return err
	}
	e.publish(run.ID, status, run.CurrentStep, StepSystemNotice,
		fmt.Sprintf("任务终结 status=%s reason=%v", status, cause))
	return cause
}

func (e *Engine) publish(runID string, status RunStatus, stepNo int, typ StepType, summary string) {
	if e.Broker != nil {
		e.Broker.Publish(runID, status, stepNo, typ, summary)
	}
}

func rebuildMessages(goal string, steps []AgentStep) []Message {
	msgs := []Message{
		{Role: "system", Content: "你是企业级 AetherGate 运维与架构助手，请合理调用已注册工具完成任务。"},
		{Role: "user", Content: goal},
	}
	for _, st := range steps {
		msgs = appendStepToMessages(msgs, st)
	}
	return msgs
}

func appendStepToMessages(msgs []Message, st AgentStep) []Message {
	if st.Type == StepToolCall {
		msgs = append(msgs,
			Message{
				Role:    "assistant",
				Content: st.Thought,
				ToolCalls: []ToolCall{{
					ID:        st.ToolCallID,
					Name:      st.ToolName,
					Arguments: st.ToolArgs,
				}},
			},
			Message{
				Role:       "tool",
				ToolCallID: st.ToolCallID,
				Content:    st.Output,
			},
		)
	}
	return msgs
}

func rebuildLoopTracker(steps []AgentStep) (lastSig string, consecutive int) {
	for _, st := range steps {
		if st.Type != StepToolCall {
			continue
		}
		sig := st.ToolName + ":" + strings.TrimSpace(string(st.ToolArgs))
		if sig == lastSig {
			consecutive++
		} else {
			lastSig = sig
			consecutive = 1
		}
	}
	return lastSig, consecutive
}
