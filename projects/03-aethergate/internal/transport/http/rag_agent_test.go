package httptransport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/agent"
	"github.com/golangExpert/aethergate/internal/billing"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/queue"
	"github.com/golangExpert/aethergate/internal/rag"
	"github.com/golangExpert/aethergate/internal/ratelimit"
	"github.com/golangExpert/aethergate/internal/repository/gormrepo"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
)

type fakeAgentLLM struct{}

func (f *fakeAgentLLM) ChatCompletion(_ context.Context, req domain.ChatCompletionRequest) (gateway.ChatCallResult, error) {
	hasToolResult := false
	var toolOut string
	for _, m := range req.Messages {
		if m.Role == "tool" {
			hasToolResult = true
			toolOut = m.Content
		}
	}
	if !hasToolResult {
		return gateway.ChatCallResult{
			ProviderName: "fake-llm",
			CostMicroUSD: 10,
			LatencyMs:    5,
			Response: domain.ChatCompletionResponse{
				Choices: []domain.ChatCompletionChoice{
					{
						FinishReason: "tool_calls",
						Message: domain.ChatMessage{
							Role:    "assistant",
							Content: "先查知识库确认错误码。",
							ToolCalls: []domain.ToolCall{
								{
									ID:   "call_kb_http",
									Type: "function",
									Function: domain.ToolCallFunction{
										Name:      "search_knowledge_base",
										Arguments: `{"query":"ERR_PGV_4092","top_k":2}`,
									},
								},
							},
						},
					},
				},
				Usage: &domain.Usage{PromptTokens: 40, CompletionTokens: 20, TotalTokens: 60},
			},
		}, nil
	}
	return gateway.ChatCallResult{
		ProviderName: "fake-llm",
		CostMicroUSD: 12,
		LatencyMs:    8,
		Response: domain.ChatCompletionResponse{
			Choices: []domain.ChatCompletionChoice{
				{
					FinishReason: "stop",
					Message: domain.ChatMessage{
						Role:    "assistant",
						Content: "结论：请使用 vector_cosine_ops 重建 HNSW 索引。引用：" + toolOut,
					},
				},
			},
			Usage: &domain.Usage{PromptTokens: 90, CompletionTokens: 30, TotalTokens: 120},
		},
	}, nil
}

// TestRAGAndAgentHTTPAndSSEEndToEnd 无需绑定任何 TCP 端口，使用 httptest.NewRecorder
// 端到端验证：文档上传(202) → 异步入库(READY) → RRF 混合检索 → Agent 提交(202) → SSE 实时进度流 → 终态回答！
func TestRAGAndAgentHTTPAndSSEEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := memrepo.NewStore()
	lim := ratelimit.NewMemoryLimiter()
	metrics := telemetry.NewMetrics()
	ledger := billing.NewAsyncLedger(store, metrics, nil, 64, 8, 50*time.Millisecond)
	defer ledger.Close(context.Background())

	gwRouter := gateway.NewWeightedRouter([]domain.ProviderConfig{
		{Name: "mock-primary", BaseURL: "http://127.0.0.1:8084/primary", Priority: 1, Weight: 100},
	})
	gwEngine := gateway.NewEngine(gwRouter, lim, ledger, metrics, nil, gateway.EngineConfig{})

	memQ := queue.NewMemoryQueue(nil)
	notifier := queue.NewMemoryProgressNotifier()
	embedder := rag.NewLocalDeterministicEmbedder(rag.DefaultEmbeddingDim)
	ragSvc := rag.NewService(store, memQ, embedder, metrics, nil)

	reg := agent.NewRegistry(metrics)
	reg.Register(agent.NewKnowledgeSearchTool(ragSvc))
	reg.Register(agent.NewCalculatorTool())
	agentEngine := agent.NewEngine(store, memQ, notifier, &fakeAgentLLM{}, reg, metrics, nil, agent.EngineConfig{WorkerID: "test-w"})

	// 拉起后台消费者模拟独立 Worker 进程
	go func() {
		_ = memQ.RunConsumer(ctx, 2, func(c context.Context, env domain.TaskEnvelope) error {
			switch env.Type {
			case domain.TaskTypeRAGIngest:
				var p domain.RAGIngestPayload
				_ = json.Unmarshal(env.Payload, &p)
				return ragSvc.ProcessIngestJob(c, p.TenantID, p.DocumentID)
			case domain.TaskTypeAgentRun:
				var p domain.AgentRunPayload
				_ = json.Unmarshal(env.Payload, &p)
				return agentEngine.ExecuteRun(c, p.RunID)
			}
			return nil
		})
	}()

	r := NewRouter(RouterDeps{
		TenantRepo:  store,
		UsageRepo:   store,
		Engine:      gwEngine,
		RAGService:  ragSvc,
		AgentEngine: agentEngine,
		TaskQueue:   memQ,
		Metrics:     metrics,
		AdminKey:    "admin-secret",
		StoreMode:   "memory",
	})

	authHeader := "Bearer " + gormrepo.DemoStandardAPIKey

	// 1. 上传知识库文档 -> 秒回 202 Accepted
	uploadBody := `{"title":"pgvector 索引排障","source":"ops-wiki","content":"# 错误码 ERR_PGV_4092\n出现 ERR_PGV_4092 时必须用 vector_cosine_ops 重建 HNSW 索引。"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/rag/documents", strings.NewReader(uploadBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("upload want 202, got %d body=%s", w.Code, w.Body.String())
	}
	var upResp struct {
		Data domain.KnowledgeDocument `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &upResp)
	docID := upResp.Data.ID

	// 2. 等待后台 Worker 将文档置为 READY
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gReq := httptest.NewRequest(http.MethodGet, "/api/v1/rag/documents/"+docID, nil)
		gReq.Header.Set("Authorization", authHeader)
		gw := httptest.NewRecorder()
		r.ServeHTTP(gw, gReq)
		var docResp struct {
			Data domain.KnowledgeDocument `json:"data"`
		}
		_ = json.Unmarshal(gw.Body.Bytes(), &docResp)
		if docResp.Data.Status == domain.DocStatusReady {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 3. 混合检索（验证精确错误码命中 + 跨租户 tenant-tight 搜不到）
	sReq := httptest.NewRequest(http.MethodPost, "/api/v1/rag/search", bytes.NewBufferString(`{"query":"ERR_PGV_4092","top_k":3}`))
	sReq.Header.Set("Authorization", authHeader)
	sReq.Header.Set("Content-Type", "application/json")
	sw := httptest.NewRecorder()
	r.ServeHTTP(sw, sReq)
	if sw.Code != http.StatusOK || !strings.Contains(sw.Body.String(), "vector_cosine_ops") {
		t.Fatalf("hybrid search failed: code=%d body=%s", sw.Code, sw.Body.String())
	}

	isoReq := httptest.NewRequest(http.MethodPost, "/api/v1/rag/search", bytes.NewBufferString(`{"query":"ERR_PGV_4092","top_k":3}`))
	isoReq.Header.Set("Authorization", "Bearer "+gormrepo.DemoTightAPIKey)
	isoReq.Header.Set("Content-Type", "application/json")
	isoW := httptest.NewRecorder()
	r.ServeHTTP(isoW, isoReq)
	if isoW.Code != http.StatusOK || !strings.Contains(isoW.Body.String(), `"count":0`) {
		t.Fatalf("multi-tenant isolation violated! body=%s", isoW.Body.String())
	}

	// 4. 提交 Agent 异步任务 -> 202 Accepted
	aReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/runs", strings.NewReader(`{"goal":"ERR_PGV_4092 怎么解决？"}`))
	aReq.Header.Set("Authorization", authHeader)
	aReq.Header.Set("Content-Type", "application/json")
	aw := httptest.NewRecorder()
	r.ServeHTTP(aw, aReq)
	if aw.Code != http.StatusAccepted {
		t.Fatalf("submit agent run want 202, got %d body=%s", aw.Code, aw.Body.String())
	}
	var runResp struct {
		Data domain.AgentRun `json:"data"`
	}
	_ = json.Unmarshal(aw.Body.Bytes(), &runResp)
	runID := runResp.Data.ID

	// 5. 订阅 SSE 进度流（包含历史步骤回放 + event: step + event: done）
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	evReq := httptest.NewRequest(http.MethodGet, "/api/v1/agent/runs/"+runID+"/events", nil).WithContext(sseCtx)
	evReq.Header.Set("Authorization", authHeader)
	evW := httptest.NewRecorder()
	r.ServeHTTP(evW, evReq)

	body := evW.Body.String()
	if evW.Code != http.StatusOK {
		t.Fatalf("SSE events want 200, got %d body=%s", evW.Code, body)
	}
	if !strings.Contains(body, "event: step") || !strings.Contains(body, "event: done") || !strings.Contains(body, "vector_cosine_ops") {
		t.Fatalf("unexpected SSE events output:\n%s", body)
	}

	// 6. 验证管理员队列观测接口
	qReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/queue/stats", nil)
	qReq.Header.Set("X-Admin-Key", "admin-secret")
	qw := httptest.NewRecorder()
	r.ServeHTTP(qw, qReq)
	if qw.Code != http.StatusOK || !strings.Contains(qw.Body.String(), `"backend":"memory"`) {
		t.Fatalf("queue stats failed: code=%d body=%s", qw.Code, qw.Body.String())
	}
}
