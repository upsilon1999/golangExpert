package mockllm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

func TestMockLLMStreamingAndIncludeUsage(t *testing.T) {
	srv := NewServer()
	srv.SetConfig(FaultConfig{ChunkDelayMs: 5, EmbeddingDim: 64})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	body := `{"model":"gpt-4o-mini","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"介绍一下 SSE 背压"}]}`
	resp, err := http.Post(ts.URL+"/primary/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	reader := bufio.NewReader(resp.Body)
	var sawDone, sawUsage bool
	var content strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 && strings.HasPrefix(line, "data: ") {
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
			if payload == "[DONE]" {
				sawDone = true
				break
			}
			var chunk domain.ChatCompletionChunk
			if uErr := json.Unmarshal([]byte(payload), &chunk); uErr == nil {
				if len(chunk.Choices) > 0 {
					content.WriteString(chunk.Choices[0].Delta.Content)
				}
				if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
					sawUsage = true
				}
			}
		}
		if err != nil {
			break
		}
	}

	if !sawDone || !sawUsage {
		t.Fatalf("expected [DONE] and usage chunk; sawDone=%v sawUsage=%v", sawDone, sawUsage)
	}
	if !strings.Contains(content.String(), "Mock:primary") {
		t.Fatalf("unexpected content: %s", content.String())
	}
}

func TestMockLLMFaultInjectionAndEmbeddings(t *testing.T) {
	srv := NewServer()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. 通过 Header 只让 primary 故障，backup 保持健康
	reqPrimary, _ := http.NewRequest(http.MethodPost, ts.URL+"/primary/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	reqPrimary.Header.Set("Content-Type", "application/json")
	reqPrimary.Header.Set("X-Mock-Primary-Fail", "429")
	respP, err := http.DefaultClient.Do(reqPrimary)
	if err != nil {
		t.Fatalf("primary request failed: %v", err)
	}
	_ = respP.Body.Close()
	if respP.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on primary, got %d", respP.StatusCode)
	}

	reqBackup, _ := http.NewRequest(http.MethodPost, ts.URL+"/backup/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	reqBackup.Header.Set("Content-Type", "application/json")
	reqBackup.Header.Set("X-Mock-Primary-Fail", "429")
	respB, err := http.DefaultClient.Do(reqBackup)
	if err != nil {
		t.Fatalf("backup request failed: %v", err)
	}
	_ = respB.Body.Close()
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on backup, got %d", respB.StatusCode)
	}

	// 2. Embeddings 支持字符串数组并输出归一化向量
	embResp, err := http.Post(ts.URL+"/primary/v1/embeddings", "application/json",
		bytes.NewBufferString(`{"model":"text-embedding-3-small","input":["Go 并发模型","Go 并发调优"],"dimensions":32}`))
	if err != nil {
		t.Fatalf("embeddings failed: %v", err)
	}
	defer embResp.Body.Close()
	if embResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 embeddings, got %d", embResp.StatusCode)
	}
	var out domain.EmbeddingResponse
	if err := json.NewDecoder(embResp.Body).Decode(&out); err != nil {
		t.Fatalf("decode embeddings: %v", err)
	}
	if len(out.Data) != 2 || len(out.Data[0].Embedding) != 32 {
		t.Fatalf("unexpected embeddings shape: count=%d dim=%d", len(out.Data), len(out.Data[0].Embedding))
	}
}

func TestMockLLMDetectsClientMidstreamCancel(t *testing.T) {
	srv := NewServer()
	srv.SetConfig(FaultConfig{ChunkDelayMs: 60, EmbeddingDim: 32})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/primary/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"long"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mock-Chunk-Count", "25")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do stream: %v", err)
	}
	reader := bufio.NewReader(resp.Body)
	// 读取前 2 帧后立刻取消客户端连接
	for i := 0; i < 2; i++ {
		_, _ = reader.ReadString('\n')
		_, _ = reader.ReadString('\n')
	}
	cancel()
	_ = resp.Body.Close()

	// 等待上游感知断连并更新计数器
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		st := srv.Stats()
		if st.Primary.CanceledMidstream >= 1 && st.Primary.ChunksSent < 25 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected mockllm to detect midstream cancel and stop early; stats=%+v", srv.Stats().Primary)
}

func TestMockLLMToolCallingReActFlow(t *testing.T) {
	srv := NewServer()

	tools := []domain.ToolDefinition{
		{Type: "function", Function: domain.ToolFunctionDef{Name: "search_knowledge_base"}},
		{Type: "function", Function: domain.ToolFunctionDef{Name: "calculator"}},
	}

	// Turn 1: 应触发 search_knowledge_base 工具调用
	req1Body, _ := json.Marshal(domain.ChatCompletionRequest{
		Model: "gpt-4o-mini",
		Messages: []domain.ChatMessage{
			{Role: "user", Content: "查 ERR_PGV_4092 并计算 (10 + 20) * 3"},
		},
		Tools: tools,
	})
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/primary/v1/chat/completions", bytes.NewReader(req1Body)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("turn 1 want 200, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	var resp1 domain.ChatCompletionResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if len(resp1.Choices) == 0 || resp1.Choices[0].FinishReason != "tool_calls" ||
		len(resp1.Choices[0].Message.ToolCalls) != 1 || resp1.Choices[0].Message.ToolCalls[0].Function.Name != "search_knowledge_base" {
		t.Fatalf("unexpected turn 1 response: %+v", resp1)
	}

	// Turn 2: 回传 search_knowledge_base 结果后，应继续调用 calculator
	req2Body, _ := json.Marshal(domain.ChatCompletionRequest{
		Model: "gpt-4o-mini",
		Messages: []domain.ChatMessage{
			{Role: "user", Content: "查 ERR_PGV_4092 并计算 (10 + 20) * 3"},
			resp1.Choices[0].Message,
			{Role: "tool", Name: "search_knowledge_base", ToolCallID: resp1.Choices[0].Message.ToolCalls[0].ID, Content: "需用 vector_cosine_ops"},
		},
		Tools: tools,
	})
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/primary/v1/chat/completions", bytes.NewReader(req2Body)))
	var resp2 domain.ChatCompletionResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.Choices[0].FinishReason != "tool_calls" || resp2.Choices[0].Message.ToolCalls[0].Function.Name != "calculator" {
		t.Fatalf("expected turn 2 calculator call, got %+v", resp2)
	}

	// Turn 3: 回传 calculator 结果后，收敛输出包含依据的最终回答
	req3Body, _ := json.Marshal(domain.ChatCompletionRequest{
		Model: "gpt-4o-mini",
		Messages: []domain.ChatMessage{
			{Role: "user", Content: "查 ERR_PGV_4092 并计算 (10 + 20) * 3"},
			resp1.Choices[0].Message,
			{Role: "tool", Name: "search_knowledge_base", ToolCallID: resp1.Choices[0].Message.ToolCalls[0].ID, Content: "需用 vector_cosine_ops"},
			resp2.Choices[0].Message,
			{Role: "tool", Name: "calculator", ToolCallID: resp2.Choices[0].Message.ToolCalls[0].ID, Content: `{"result":90}`},
		},
		Tools: tools,
	})
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/primary/v1/chat/completions", bytes.NewReader(req3Body)))
	var resp3 domain.ChatCompletionResponse
	_ = json.Unmarshal(rec3.Body.Bytes(), &resp3)
	if resp3.Choices[0].FinishReason != "stop" || !strings.Contains(resp3.Choices[0].Message.Content, "vector_cosine_ops") || !strings.Contains(resp3.Choices[0].Message.Content, "90") {
		t.Fatalf("expected grounded final answer, got %+v", resp3)
	}
}
