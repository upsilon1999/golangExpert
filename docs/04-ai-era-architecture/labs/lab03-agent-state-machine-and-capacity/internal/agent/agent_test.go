package agent

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestUnit_AgentNormalMultiStep(t *testing.T) {
	store := NewMemoryStore()
	ledger := NewSideEffectTicketLedger()
	tools := NewToolRegistry()
	RegisterDemoTools(tools, ledger)
	broker := NewProgressBroker()

	ctx := context.Background()
	run := &AgentRun{
		ID:       "run-normal-1",
		TenantID: "tenant-acme",
		Goal:     "请排查 ERR_PGV_4092，估算成本并创建跟进工单",
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	claimed, err := store.ClaimNextRun(ctx, "worker-A", 10*time.Second)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextRun failed: run=%v err=%v", claimed, err)
	}

	eng := &Engine{
		WorkerID: "worker-A",
		Store:    store,
		LLM:      NewMockScriptedLLM(ScenarioNormalMultiStep),
		Tools:    tools,
		Broker:   broker,
		Policy:   DefaultBudgetPolicy(),
	}
	if err := eng.ProcessRun(ctx, claimed); err != nil {
		t.Fatalf("ProcessRun failed: %v", err)
	}

	got, err := store.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun failed: %v", err)
	}
	if got.Status != StatusCompleted {
		t.Fatalf("expected status COMPLETED, got %s (err=%s)", got.Status, got.ErrorMessage)
	}
	if got.CurrentStep != 4 {
		t.Fatalf("expected 4 steps (3 tools + 1 final), got %d", got.CurrentStep)
	}
	if !strings.Contains(got.FinalAnswer, "INC-0001") {
		t.Fatalf("expected final answer to mention INC-0001, got: %s", got.FinalAnswer)
	}
	if ledger.CreatedCount() != 1 {
		t.Fatalf("expected exactly 1 ticket created, got %d", ledger.CreatedCount())
	}
}

func TestUnit_AgentCrashAndResumeNoDuplicateSideEffect(t *testing.T) {
	store := NewMemoryStore()
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })

	ledger := NewSideEffectTicketLedger()
	tools := NewToolRegistry()
	RegisterDemoTools(tools, ledger)

	ctx := context.Background()
	run := &AgentRun{
		ID:       "run-crash-resume",
		TenantID: "tenant-acme",
		Goal:     "排查 ERR_PGV_4092 并建单（中途模拟双阶段崩溃）",
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	// 1. Worker A 抢占任务并在第 2 步落库后瞬间崩溃（模拟 OOMKill）
	claimedA, _ := store.ClaimNextRun(ctx, "worker-A", 5*time.Second)
	engA := &Engine{
		WorkerID:                  "worker-A",
		Store:                     store,
		LLM:                       NewMockScriptedLLM(ScenarioNormalMultiStep),
		Tools:                     tools,
		Policy:                    DefaultBudgetPolicy(),
		FaultInjectCrashAfterStep: 2,
	}
	if err := engA.ProcessRun(ctx, claimedA); !errors.Is(err, ErrWorkerCrashed) {
		t.Fatalf("expected ErrWorkerCrashed, got %v", err)
	}

	// 租约未过期时，Worker B 绝不能误抢占（防脑裂）
	if premature, _ := store.ClaimNextRun(ctx, "worker-B", 5*time.Second); premature != nil {
		t.Fatalf("worker-B should not claim before lease expiry, got %+v", premature)
	}

	// 2. 推进时钟 6 秒使租约过期，Worker B 接管任务；但故意在 Step 3 写副作用工单之后、落库检查点之前再崩一次！
	now = now.Add(6 * time.Second)
	claimedB, _ := store.ClaimNextRun(ctx, "worker-B", 5*time.Second)
	if claimedB == nil || claimedB.CurrentStep != 2 {
		t.Fatalf("expected worker-B to resume at step 2, got %+v", claimedB)
	}
	engB := &Engine{
		WorkerID:                             "worker-B",
		Store:                                store,
		LLM:                                  NewMockScriptedLLM(ScenarioNormalMultiStep),
		Tools:                                tools,
		Policy:                               DefaultBudgetPolicy(),
		FaultInjectCrashBeforeCheckpointStep: 3, // Step 3 工单刚建完就崩！
	}
	if err := engB.ProcessRun(ctx, claimedB); !errors.Is(err, ErrWorkerCrashed) {
		t.Fatalf("expected second ErrWorkerCrashed before checkpoint, got %v", err)
	}
	if ledger.CreatedCount() != 1 {
		t.Fatalf("expected ticket already created once before crash, got %d", ledger.CreatedCount())
	}

	// 3. 租约再次过期，Worker C 接管任务并最终跑完！
	now = now.Add(6 * time.Second)
	claimedC, _ := store.ClaimNextRun(ctx, "worker-C", 5*time.Second)
	engC := &Engine{
		WorkerID: "worker-C",
		Store:    store,
		LLM:      NewMockScriptedLLM(ScenarioNormalMultiStep),
		Tools:    tools,
		Policy:   DefaultBudgetPolicy(),
	}
	if err := engC.ProcessRun(ctx, claimedC); err != nil {
		t.Fatalf("worker-C resume failed: %v", err)
	}

	// 4. 核心不变量验证：
	// - Step 1 (search_kb) 和 Step 2 (calc_token_cost) 已经落盘，绝未被 Worker B/C 重跑（调用次数 == 1）！
	// - Step 3 (create_ticket) 虽然因崩溃重调了 1 次，但凭借确定性 idempotencyKey，工单系统里只建了 1 张工单！
	if got := tools.CallCount("search_kb"); got != 1 {
		t.Fatalf("expected search_kb called exactly 1 time across resumes, got %d", got)
	}
	if got := tools.CallCount("calc_token_cost"); got != 1 {
		t.Fatalf("expected calc_token_cost called exactly 1 time across resumes, got %d", got)
	}
	if got := tools.CallCount("create_ticket"); got != 2 {
		t.Fatalf("expected create_ticket invoked twice (once crashed before checkpoint, once retried), got %d", got)
	}
	if ledger.CreatedCount() != 1 {
		t.Fatalf("IDEMPOTENCY VIOLATION: expected 1 real ticket, got %d", ledger.CreatedCount())
	}

	finalRun, _ := store.GetRun(ctx, run.ID)
	if finalRun.Status != StatusCompleted || !strings.Contains(finalRun.FinalAnswer, `"deduplicated":true`) {
		t.Fatalf("expected completed run with deduplicated ticket, got status=%s answer=%s",
			finalRun.Status, finalRun.FinalAnswer)
	}
}

func TestUnit_AgentCircuitBreakers(t *testing.T) {
	tests := []struct {
		name       string
		scenario   MockScenario
		policy     BudgetPolicy
		wantErr    error
		wantStatus RunStatus
	}{
		{
			name:     "repeated identical tool call loop breaker",
			scenario: ScenarioInfiniteLoop,
			policy: BudgetPolicy{
				MaxSteps:               10,
				MaxTotalTokens:         10000,
				RunTimeout:             5 * time.Second,
				DefaultToolTimeout:     1 * time.Second,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 2,
			},
			wantErr:    ErrLoopDetected,
			wantStatus: StatusFailed,
		},
		{
			name:     "max steps hard limit breaker",
			scenario: ScenarioMaxStepsOnly,
			policy: BudgetPolicy{
				MaxSteps:               3,
				MaxTotalTokens:         10000,
				RunTimeout:             5 * time.Second,
				DefaultToolTimeout:     1 * time.Second,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 5,
			},
			wantErr:    ErrMaxStepsExceeded,
			wantStatus: StatusFailed,
		},
		{
			name:     "token budget hard limit breaker",
			scenario: ScenarioTokenExplosion,
			policy: BudgetPolicy{
				MaxSteps:               10,
				MaxTotalTokens:         5000,
				RunTimeout:             5 * time.Second,
				DefaultToolTimeout:     1 * time.Second,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 5,
			},
			wantErr:    ErrTokenBudgetExceeded,
			wantStatus: StatusFailed,
		},
		{
			name:     "slow tool timeout gracefully observed and recovered by LLM",
			scenario: ScenarioSlowTool,
			policy: BudgetPolicy{
				MaxSteps:               5,
				MaxTotalTokens:         10000,
				RunTimeout:             5 * time.Second,
				DefaultToolTimeout:     150 * time.Millisecond,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 2,
			},
			wantErr:    nil,
			wantStatus: StatusCompleted,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			beforeG := runtime.NumGoroutine()
			store := NewMemoryStore()
			tools := NewToolRegistry()
			RegisterDemoTools(tools, NewSideEffectTicketLedger())

			ctx := context.Background()
			run := &AgentRun{ID: "run-" + tc.name, Goal: "test goal"}
			_ = store.CreateRun(ctx, run)
			claimed, _ := store.ClaimNextRun(ctx, "worker-1", 5*time.Second)

			eng := &Engine{
				WorkerID: "worker-1",
				Store:    store,
				LLM:      NewMockScriptedLLM(tc.scenario),
				Tools:    tools,
				Policy:   tc.policy,
			}
			err := eng.ProcessRun(ctx, claimed)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}

			got, _ := store.GetRun(ctx, run.ID)
			if got.Status != tc.wantStatus {
				t.Fatalf("expected status %s, got %s", tc.wantStatus, got.Status)
			}
			afterG := runtime.NumGoroutine()
			if afterG > beforeG+2 {
				t.Fatalf("potential goroutine leak: before=%d after=%d", beforeG, afterG)
			}
		})
	}
}

func TestUnit_AgentCooperativeCancelAndSSEBroker(t *testing.T) {
	store := NewMemoryStore()
	tools := NewToolRegistry()
	RegisterDemoTools(tools, NewSideEffectTicketLedger())
	broker := NewProgressBroker()

	ctx := context.Background()
	run := &AgentRun{ID: "run-cancel-1", Goal: "cancel test"}
	_ = store.CreateRun(ctx, run)
	claimed, _ := store.ClaimNextRun(ctx, "worker-1", 5*time.Second)

	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	eventsCh, unsub := broker.Subscribe(subCtx, run.ID, 16)
	defer unsub()

	// 用户在任务开始执行前点击了“停止生成”
	if err := store.RequestCancel(ctx, run.ID); err != nil {
		t.Fatalf("RequestCancel: %v", err)
	}

	eng := &Engine{
		WorkerID: "worker-1",
		Store:    store,
		LLM:      NewMockScriptedLLM(ScenarioNormalMultiStep),
		Tools:    tools,
		Broker:   broker,
		Policy:   DefaultBudgetPolicy(),
	}
	err := eng.ProcessRun(ctx, claimed)
	if !errors.Is(err, ErrRunCancelled) {
		t.Fatalf("expected ErrRunCancelled, got %v", err)
	}
	got, _ := store.GetRun(ctx, run.ID)
	if got.Status != StatusCancelled {
		t.Fatalf("expected CANCELLED, got %s", got.Status)
	}

	// 验证 SSE Broker 收到取消终态事件
	receivedCancel := false
	for len(eventsCh) > 0 {
		ev := <-eventsCh
		if ev.Status == StatusCancelled {
			receivedCancel = true
		}
	}
	if !receivedCancel {
		t.Fatalf("expected broker to deliver CANCELLED event")
	}
}

func TestUnit_ToolValidationAndUTF8Truncation(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(ToolDefinition{
		Name:           "echo_zh",
		RequiredFields: []string{"text"},
		Timeout:        time.Second,
	}, func(_ context.Context, args json.RawMessage, _ string) (string, error) {
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(args, &in)
		return in.Text, nil
	})

	// 1. 缺失必填字段应直接被 Schema 校验拦下，绝不执行工具
	_, err := reg.Execute(context.Background(), ToolCall{
		Name:      "echo_zh",
		Arguments: json.RawMessage(`{}`),
	}, "k1", time.Second, 100)
	if !errors.Is(err, ErrToolValidation) {
		t.Fatalf("expected ErrToolValidation, got %v", err)
	}
	if reg.CallCount("echo_zh") != 0 {
		t.Fatalf("tool handler should not execute when validation fails")
	}

	// 2. 超长中文输出必须按完整 UTF-8 rune 边界安全截断，严禁产生损坏字节
	longChinese := strings.Repeat("架构师容量估算与状态机", 10)
	out, err := reg.Execute(context.Background(), ToolCall{
		Name:      "echo_zh",
		Arguments: json.RawMessage(`{"text":"` + longChinese + `"}`),
	}, "k2", time.Second, 40)
	if err != nil {
		t.Fatalf("Execute unexpected error: %v", err)
	}
	if len(out) > 40 {
		t.Fatalf("expected output <= 40 bytes, got %d", len(out))
	}
	if !utf8.ValidString(out) {
		t.Fatalf("truncated output corrupted UTF-8 bytes: %q", out)
	}
	if !strings.HasSuffix(out, "...[truncated]") {
		t.Fatalf("expected truncation marker, got %q", out)
	}
}

func TestUnit_ProgressBrokerReplayAndLiveTailDedup(t *testing.T) {
	store := NewMemoryStore()
	broker := NewProgressBroker()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	run := &AgentRun{ID: "run-sse-replay", Goal: "sse replay test"}
	_ = store.CreateRun(ctx, run)
	claimed, _ := store.ClaimNextRun(ctx, "worker-1", 10*time.Second)

	// 模拟已落盘 Step 1 和 Step 2，客户端断线重连携带 Last-Event-ID / afterStepNo=1
	claimed.CurrentStep = 1
	_ = store.SaveStepAndAdvanceRun(ctx, claimed, &AgentStep{
		RunID: run.ID, StepNo: 1, Type: StepToolCall, ToolName: "search_kb", Output: "ok1", CreatedAt: time.Now(),
	})
	claimed.CurrentStep = 2
	_ = store.SaveStepAndAdvanceRun(ctx, claimed, &AgentStep{
		RunID: run.ID, StepNo: 2, Type: StepToolCall, ToolName: "calc_token_cost", Output: "ok2", CreatedAt: time.Now(),
	})

	stream, err := broker.SubscribeWithReplay(ctx, store, run.ID, 1)
	if err != nil {
		t.Fatalf("SubscribeWithReplay failed: %v", err)
	}

	// 模拟实时事件：故意发一条重复的 Step 2（应被去重）+ 新 Step 3 + 终态 COMPLETED
	broker.Publish(run.ID, StatusRunning, 2, StepToolCall, "dup step 2")
	broker.Publish(run.ID, StatusRunning, 3, StepToolCall, "live step 3")
	broker.Publish(run.ID, StatusCompleted, 4, StepFinalAnswer, "done")

	var gotSteps []int
	for ev := range stream {
		gotSteps = append(gotSteps, ev.StepNo)
	}
	// 期望严格收到 [2 (replay), 3 (live), 4 (live terminal)]，绝不包含 Step 1 也不重复 Step 2！
	if len(gotSteps) != 3 || gotSteps[0] != 2 || gotSteps[1] != 3 || gotSteps[2] != 4 {
		t.Fatalf("unexpected replayed+live step sequence: %v (want [2 3 4])", gotSteps)
	}
}

