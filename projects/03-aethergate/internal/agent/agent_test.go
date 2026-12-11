package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/queue"
	"github.com/golangExpert/aethergate/internal/rag"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
)

type scriptedLLM struct {
	mu    sync.Mutex
	calls int
	fn    func(callIndex int, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error)
}

func (s *scriptedLLM) ChatCompletion(_ context.Context, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	s.mu.Unlock()
	return s.fn(idx, req)
}

func TestEvalArithmeticSafetyAndPrecedence(t *testing.T) {
	cases := []struct {
		expr    string
		want    float64
		wantErr bool
	}{
		{"(120 + 80) * 15 / 100", 30, false},
		{"-10 + 3 * 4", 2, false},
		{"10 / 0", 0, true},
		{"1 + os.Exit(1)", 0, true},
		{"((1 + 2)", 0, true},
	}
	for _, tc := range cases {
		got, err := EvalArithmetic(tc.expr)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("expr %q: expected error, got %v", tc.expr, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("expr %q: unexpected err: %v", tc.expr, err)
		}
		if got != tc.want {
			t.Fatalf("expr %q: want %v got %v", tc.expr, tc.want, got)
		}
	}
}

func TestAgentEndToEndRAGToolCalculatorAndIdempotentTicket(t *testing.T) {
	ctx := context.Background()
	store := memrepo.NewStore()
	memQ := queue.NewMemoryQueue(nil)
	bus := queue.NewMemoryProgressNotifier()
	metrics := telemetry.NewMetrics()
	embedder := rag.NewLocalDeterministicEmbedder(rag.DefaultEmbeddingDim)
	ragSvc := rag.NewService(store, memQ, embedder, metrics, nil)

	// 1. 准备企业知识库文档并走完异步入库流水线
	doc, created, err := ragSvc.UploadDocument(ctx, "tenant-demo", "PostgreSQL pgvector 排障手册", "wiki",
		"# 错误码 ERR_PGV_4092\n当出现 ERR_PGV_4092 时，原因是 HNSW 索引操作符类错误，请改用 vector_cosine_ops 重建索引。每 100 万次向量查询成本约 12 美元。")
	if err != nil || !created {
		t.Fatalf("upload doc failed: created=%v err=%v", created, err)
	}
	if err := ragSvc.ProcessIngestJob(ctx, "tenant-demo", doc.ID); err != nil {
		t.Fatalf("process ingest failed: %v", err)
	}

	// 验证同内容重复上传完全幂等（不会重复创建文档）
	doc2, created2, err := ragSvc.UploadDocument(ctx, "tenant-demo", "PostgreSQL pgvector 排障手册", "wiki",
		"# 错误码 ERR_PGV_4092\n当出现 ERR_PGV_4092 时，原因是 HNSW 索引操作符类错误，请改用 vector_cosine_ops 重建索引。每 100 万次向量查询成本约 12 美元。")
	if err != nil || created2 || doc2.ID != doc.ID {
		t.Fatalf("expected idempotent dedupe: created2=%v id=%s vs %s err=%v", created2, doc2.ID, doc.ID, err)
	}

	// 2. 构建安全工具集与脚本化 ReAct LLM（第1步查 RAG，第2步调计算器，第3步建工单，第4步汇总）
	reg := NewRegistry(metrics)
	reg.Register(NewKnowledgeSearchTool(ragSvc))
	reg.Register(NewCalculatorTool())
	reg.Register(NewTenantUsageTool(store))
	reg.Register(NewCreateSupportTicketTool(store))

	llm := &scriptedLLM{
		fn: func(callIndex int, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
			switch callIndex {
			case 0:
				return makeToolTurn("call_1", "search_knowledge_base", `{"query":"ERR_PGV_4092","top_k":2}`, 120), nil
			case 1:
				return makeToolTurn("call_2", "calculator", `{"expression":"12 * 5"}`, 150), nil
			case 2:
				return makeToolTurn("call_3", "create_support_ticket", `{"title":"修复 ERR_PGV_4092","severity":"high","description":"需重建 vector_cosine_ops 索引"}`, 160), nil
			default:
				// 验证前面的工具 Observation 确实已全部注入历史 messages
				var toolBlob strings.Builder
				for _, m := range req.Messages {
					if m.Role == "tool" {
						toolBlob.WriteString(m.Content)
						toolBlob.WriteString("\n")
					}
				}
				return makeFinalTurn("已查明 ERR_PGV_4092 需使用 vector_cosine_ops，500万次成本=60美元，工单已建。依据："+toolBlob.String(), 180), nil
			}
		},
	}

	engine := NewEngine(store, memQ, bus, llm, reg, metrics, nil, EngineConfig{WorkerID: "w1"})
	run, err := engine.SubmitRun(ctx, "tenant-demo", 1, SubmitRunRequest{
		Goal:           "排查 ERR_PGV_4092 并计算 12 * 5 成本并建工单",
		MaxSteps:       6,
		MaxTotalTokens: 5000,
	})
	if err != nil {
		t.Fatalf("submit run failed: %v", err)
	}

	if err := engine.ExecuteRun(ctx, run.ID); err != nil {
		t.Fatalf("execute run failed: %v", err)
	}

	gotRun, steps, err := engine.GetRun(ctx, "tenant-demo", run.ID)
	if err != nil {
		t.Fatalf("get run failed: %v", err)
	}
	if gotRun.Status != domain.AgentStatusCompleted {
		t.Fatalf("expected COMPLETED, got %s (err=%s)", gotRun.Status, gotRun.ErrorMessage)
	}
	if !strings.Contains(gotRun.FinalAnswer, "vector_cosine_ops") || !strings.Contains(gotRun.FinalAnswer, "60") {
		t.Fatalf("expected RAG citation and calc result in final answer, got: %s", gotRun.FinalAnswer)
	}
	// 3 次 tool_call + 3 次 tool_result + 1 次 final_answer = 7 个持久化步骤
	if len(steps) != 7 {
		t.Fatalf("expected 7 persisted steps, got %d", len(steps))
	}

	tickets, err := engine.ListTickets(ctx, "tenant-demo", 10)
	if err != nil || len(tickets) != 1 {
		t.Fatalf("expected exactly 1 support ticket, got %d err=%v", len(tickets), err)
	}
}

func TestAgentCrashRecoveryFromExpiredLeaseAndIdempotentReplay(t *testing.T) {
	ctx := context.Background()
	store := memrepo.NewStore()
	reg := NewRegistry(nil)
	reg.Register(NewCreateSupportTicketTool(store))

	// 模拟 Worker-1 在 step 1（tool_call 已写入，且工单工具已执行过一次但 tool_result 尚未写盘前）突然 OOMKill 崩溃！
	run, err := store.CreateRun(ctx, domain.AgentRun{
		ID:             "run-crash-1",
		TenantID:       "tenant-demo",
		Goal:           "请帮我创建一个紧急故障工单",
		Model:          "gpt-4o-mini",
		Status:         domain.AgentStatusPending,
		MaxSteps:       5,
		MaxTotalTokens: 5000,
		TimeoutSec:     30,
	})
	if err != nil {
		t.Fatalf("create run err: %v", err)
	}
	claimed, err := store.ClaimRunLease(ctx, run.ID, "worker-dead", 10*time.Millisecond)
	if err != nil {
		t.Fatalf("claim lease err: %v", err)
	}

	idemKey := fmt.Sprintf("%s:step-1:create_support_ticket", run.ID)
	_, err = store.AppendStep(ctx, domain.AgentStep{
		RunID:          run.ID,
		StepNo:         1,
		StepType:       domain.StepTypeToolCall,
		ToolName:       "create_support_ticket",
		ToolCallID:     "call_tkt_1",
		ToolArgs:       `{"title":"OOM恢复测试","severity":"critical","description":"测试断点续跑不重复建单"}`,
		IdempotencyKey: idemKey,
		Content:        "准备创建工单",
	})
	if err != nil {
		t.Fatalf("append step err: %v", err)
	}
	// 预先模拟 Worker-1 在崩溃前已经向工单表写入了那条记录
	_, _, err = store.CreateTicketIdempotent(ctx, domain.SupportTicket{
		ID:             "tkt-first",
		TenantID:       "tenant-demo",
		IdempotencyKey: idemKey,
		Title:          "OOM恢复测试",
		Severity:       "critical",
		Description:    "测试断点续跑不重复建单",
	})
	if err != nil {
		t.Fatalf("seed ticket err: %v", err)
	}

	past := time.Now().UTC().Add(-2 * time.Second)
	_, err = store.UpdateRunProgress(ctx, claimed.ID, claimed.Version, domain.AgentRunProgress{
		Status:         domain.AgentStatusWaitingTool,
		LeaseOwner:     "worker-dead",
		LeaseExpiresAt: &past,
		CurrentStep:    1,
	})
	if err != nil {
		t.Fatalf("update progress err: %v", err)
	}

	// Worker-2 接管过期租约并续跑：补完悬空 tool_result 后仅需调 1 次 LLM 即可收尾，且工单总数仍严格为 1！
	llmCalls := 0
	llm := &scriptedLLM{
		fn: func(_ int, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
			llmCalls++
			// 确认重建的历史消息里已包含幂等重放得到的 tkt-first
			found := false
			for _, m := range req.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "tkt-first") {
					found = true
				}
			}
			if !found {
				return gateway.ChatCallResult{}, fmt.Errorf("missing reconstructed tool observation with tkt-first")
			}
			return makeFinalTurn("工单 tkt-first 已确认创建完成（幂等恢复零重复）。", 80), nil
		},
	}

	worker2 := NewEngine(store, nil, nil, llm, reg, nil, nil, EngineConfig{WorkerID: "worker-alive"})
	if err := worker2.ExecuteRun(ctx, run.ID); err != nil {
		t.Fatalf("worker2 resume failed: %v", err)
	}

	gotRun, steps, _ := worker2.GetRun(ctx, "tenant-demo", run.ID)
	if gotRun.Status != domain.AgentStatusCompleted {
		t.Fatalf("expected COMPLETED after recovery, got %s (%s)", gotRun.Status, gotRun.ErrorMessage)
	}
	if llmCalls != 1 {
		t.Fatalf("expected exactly 1 LLM call on resume, got %d", llmCalls)
	}
	if len(steps) != 3 {
		t.Fatalf("expected 3 steps (tool_call, tool_result, final_answer), got %d", len(steps))
	}
	tickets, _ := store.ListTickets(ctx, "tenant-demo", 10)
	if len(tickets) != 1 || tickets[0].ID != "tkt-first" {
		t.Fatalf("idempotency violated! expected 1 ticket (tkt-first), got %+v", tickets)
	}
}

func TestAgentCircuitBreakersLoopAndTokenBudgetAndCancel(t *testing.T) {
	ctx := context.Background()
	store := memrepo.NewStore()
	reg := NewRegistry(nil)
	reg.Register(NewCalculatorTool())

	// 1. 连续相同工具调用死循环熔断
	loopLLM := &scriptedLLM{
		fn: func(idx int, _ domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
			return makeToolTurn(fmt.Sprintf("call_%d", idx), "calculator", `{"expression":"1+1"}`, 50), nil
		},
	}
	engLoop := NewEngine(store, nil, nil, loopLLM, reg, nil, nil, EngineConfig{MaxConsecutiveSameCall: 2})
	r1, _ := engLoop.SubmitRun(ctx, "tenant-demo", 1, SubmitRunRequest{Goal: "loop test", MaxSteps: 10, MaxTotalTokens: 10000})
	_ = engLoop.ExecuteRun(ctx, r1.ID)
	got1, _, _ := engLoop.GetRun(ctx, "tenant-demo", r1.ID)
	if got1.Status != domain.AgentStatusFailed || !strings.Contains(got1.ErrorMessage, "repeated identical tool call") {
		t.Fatalf("expected loop circuit breaker FAILED, got status=%s err=%q", got1.Status, got1.ErrorMessage)
	}

	// 2. Token 预算熔断（O(N^2) 成本止损）
	expensiveLLM := &scriptedLLM{
		fn: func(idx int, _ domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
			return makeToolTurn(fmt.Sprintf("call_%d", idx), "calculator", fmt.Sprintf(`{"expression":"%d+1"}`, idx), 300), nil
		},
	}
	engBudget := NewEngine(store, nil, nil, expensiveLLM, reg, nil, nil, EngineConfig{})
	r2, _ := engBudget.SubmitRun(ctx, "tenant-demo", 1, SubmitRunRequest{Goal: "budget test", MaxSteps: 10, MaxTotalTokens: 200})
	_ = engBudget.ExecuteRun(ctx, r2.ID)
	got2, _, _ := engBudget.GetRun(ctx, "tenant-demo", r2.ID)
	if got2.Status != domain.AgentStatusFailed || !strings.Contains(got2.ErrorMessage, "exceeded budget") {
		t.Fatalf("expected budget circuit breaker FAILED, got status=%s err=%q", got2.Status, got2.ErrorMessage)
	}

	// 3. 协作式取消（PENDING 时直接取消）
	r3, _ := engBudget.SubmitRun(ctx, "tenant-demo", 1, SubmitRunRequest{Goal: "cancel me"})
	cancelled, err := engBudget.CancelRun(ctx, "tenant-demo", r3.ID)
	if err != nil || cancelled.Status != domain.AgentStatusCancelled {
		t.Fatalf("expected CANCELLED, got %+v err=%v", cancelled, err)
	}
}

func makeToolTurn(callID, name, args string, tokens int) gateway.ChatCallResult {
	var raw json.RawMessage = []byte(args)
	_ = raw
	return gateway.ChatCallResult{
		ProviderName: "mock-primary",
		CostMicroUSD: 15,
		LatencyMs:    12,
		Response: domain.ChatCompletionResponse{
			Choices: []domain.ChatCompletionChoice{
				{
					FinishReason: "tool_calls",
					Message: domain.ChatMessage{
						Role:    "assistant",
						Content: "Calling tool " + name,
						ToolCalls: []domain.ToolCall{
							{
								ID:   callID,
								Type: "function",
								Function: domain.ToolCallFunction{
									Name:      name,
									Arguments: args,
								},
							},
						},
					},
				},
			},
			Usage: &domain.Usage{PromptTokens: tokens / 2, CompletionTokens: tokens - tokens/2, TotalTokens: tokens},
		},
	}
}

func makeFinalTurn(answer string, tokens int) gateway.ChatCallResult {
	return gateway.ChatCallResult{
		ProviderName: "mock-primary",
		CostMicroUSD: 20,
		LatencyMs:    18,
		Response: domain.ChatCompletionResponse{
			Choices: []domain.ChatCompletionChoice{
				{
					FinishReason: "stop",
					Message:      domain.ChatMessage{Role: "assistant", Content: answer},
				},
			},
			Usage: &domain.Usage{PromptTokens: tokens / 2, CompletionTokens: tokens - tokens/2, TotalTokens: tokens},
		},
	}
}
