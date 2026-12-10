package gateway

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/billing"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/mockllm"
	"github.com/golangExpert/aethergate/internal/ratelimit"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
)

func setupTestGateway(t *testing.T) (*Engine, *mockllm.Server, *memrepo.Store, *billing.AsyncLedger, *httptest.Server) {
	t.Helper()
	mockSrv := mockllm.NewServer()
	mockSrv.SetConfig(mockllm.FaultConfig{ChunkDelayMs: 5, EmbeddingDim: 32})
	mockTS := httptest.NewServer(mockSrv)
	t.Cleanup(mockTS.Close)

	store := memrepo.NewStore()
	metrics := telemetry.NewMetrics()
	ledger := billing.NewAsyncLedger(store, metrics, nil, 128, 8, 10*time.Millisecond)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ledger.Close(ctx)
	})

	router := NewWeightedRouter([]domain.ProviderConfig{
		{
			Name:                  "mock-primary",
			BaseURL:               mockTS.URL + "/primary",
			Priority:              1,
			Weight:                100,
			TTFTTimeout:           300 * time.Millisecond,
			Cooldown:              5 * time.Second,
			InputPriceMicroPer1M:  150_000,
			OutputPriceMicroPer1M: 600_000,
		},
		{
			Name:                  "mock-backup",
			BaseURL:               mockTS.URL + "/backup",
			Priority:              2,
			Weight:                100,
			TTFTTimeout:           1 * time.Second,
			Cooldown:              5 * time.Second,
			InputPriceMicroPer1M:  100_000,
			OutputPriceMicroPer1M: 400_000,
		},
	})

	limiter := ratelimit.NewMemoryLimiter()
	eng := NewEngine(router, limiter, ledger, metrics, nil, EngineConfig{
		DefaultMaxTokens: 200,
		ChunkIdleTimeout: 3 * time.Second,
	})

	identity := domain.AuthIdentity{
		Tenant: domain.Tenant{ID: "tenant-demo", Name: "Demo", RPMLimit: 100, TPMLimit: 50000, IsActive: true},
		APIKey: domain.APIKey{ID: 1, TenantID: "tenant-demo", IsActive: true},
	}

	gwTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			eng.HandleChatCompletions(w, r, identity)
		case "/v1/embeddings":
			eng.HandleEmbeddings(w, r, identity)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gwTS.Close)

	return eng, mockSrv, store, ledger, gwTS
}

func TestGatewayFallbackOnPrimary429AndTTFTTimeout(t *testing.T) {
	eng, mockSrv, store, ledger, gwTS := setupTestGateway(t)

	// 场景 1：主通道注入 429 -> 应自动在首字节前切换到 mock-backup 并标记 primary 冷却
	req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"测试降级"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mock-Primary-Fail", "429")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after fallback, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-AetherGate-Provider"); got != "mock-backup" {
		t.Fatalf("expected fallback provider mock-backup, got %q", got)
	}
	if got := resp.Header.Get("X-AetherGate-Fallback"); got != "true" {
		t.Fatalf("expected X-AetherGate-Fallback=true, got %q", got)
	}

	// 读取完整流触发异步记账
	scanner := bufio.NewReader(resp.Body)
	for {
		_, rErr := scanner.ReadBytes('\n')
		if rErr != nil {
			break
		}
	}

	// 场景 2：重置冷却，主通道注入 500ms TTFT 超过 300ms 上限 -> 同样无缝切换 backup
	eng.Router().ResetCooldowns()
	req2, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"测试 TTFT 超时降级"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Mock-Primary-TTFT-Ms", "500")

	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("ttft fallback req failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || resp2.Header.Get("X-AetherGate-Provider") != "mock-backup" {
		t.Fatalf("expected TTFT fallback to mock-backup, status=%d provider=%s", resp2.StatusCode, resp2.Header.Get("X-AetherGate-Provider"))
	}

	// 验证账单落库与统计
	_ = ledger.Close(context.Background())
	sum, _ := store.SummarizeUsage(context.Background(), "tenant-demo")
	if sum.TotalRequests != 2 || sum.FallbackRequests != 2 || sum.TotalCostMicroUSD <= 0 {
		t.Fatalf("unexpected usage summary: %+v", sum)
	}
	if mockSrv.Stats().Backup.ChatRequests != 2 {
		t.Fatalf("expected backup chat requests=2, got %d", mockSrv.Stats().Backup.ChatRequests)
	}
}

func TestGatewayNeverFallbacksOn400BadRequest(t *testing.T) {
	_, mockSrv, _, _, gwTS := setupTestGateway(t)

	req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":false,"messages":[{"role":"user","content":"bad"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mock-Primary-Fail", "400")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("req failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 passthrough without fallback, got %d", resp.StatusCode)
	}
	if mockSrv.Stats().Backup.ChatRequests != 0 {
		t.Fatalf("400 must NEVER trigger backup fallback, but backup got %d requests", mockSrv.Stats().Backup.ChatRequests)
	}
}

func TestGatewayLargeFrameOver64KBAndClientDisconnectStopLoss(t *testing.T) {
	_, mockSrv, store, ledger, gwTS := setupTestGateway(t)

	// 1. 验证 >64KB 单行 SSE 帧透传零截断（若误用 bufio.Scanner 必爆 bufio.Scanner: token too long）
	reqBig, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"big frame"}]}`))
	reqBig.Header.Set("Content-Type", "application/json")
	reqBig.Header.Set("X-Mock-Chunk-Count", "2")
	reqBig.Header.Set("X-Mock-Chunk-Bytes", "80000") // 80KB > 64KB!

	respBig, err := http.DefaultClient.Do(reqBig)
	if err != nil {
		t.Fatalf("big frame req failed: %v", err)
	}
	readerBig := bufio.NewReader(respBig.Body)
	totalBytes := 0
	for {
		line, rErr := readerBig.ReadBytes('\n')
		totalBytes += len(line)
		if rErr != nil {
			break
		}
	}
	_ = respBig.Body.Close()
	if totalBytes < 160_000 {
		t.Fatalf("expected >=160KB streamed without truncation, got %d bytes", totalBytes)
	}

	// 2. 验证客户端中途断连止损：取消上游 + 对已吐出部分兜底估算计费（Estimated=true, ClientCanceled=true）
	mockSrv.Reset()
	mockSrv.SetConfig(mockllm.FaultConfig{ChunkDelayMs: 60, EmbeddingDim: 32})

	ctx, cancel := context.WithCancel(context.Background())
	reqCancel, _ := http.NewRequestWithContext(ctx, http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"请写一篇很长的分布式架构论文"}]}`))
	reqCancel.Header.Set("Content-Type", "application/json")
	reqCancel.Header.Set("X-Mock-Chunk-Count", "30")

	respCancel, err := http.DefaultClient.Do(reqCancel)
	if err != nil {
		t.Fatalf("cancel test req failed: %v", err)
	}
	rCancel := bufio.NewReader(respCancel.Body)
	// 只读前 2 帧就模拟前端点击“停止生成”
	for i := 0; i < 4; i++ {
		_, _ = rCancel.ReadBytes('\n')
	}
	cancel()
	_ = respCancel.Body.Close()

	// 等待上游感知断连与异步计费落盘
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mockSrv.Stats().Primary.CanceledMidstream >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mockSrv.Stats().Primary.CanceledMidstream < 1 || mockSrv.Stats().Primary.ChunksSent >= 30 {
		t.Fatalf("expected upstream midstream stop-loss, stats=%+v", mockSrv.Stats().Primary)
	}

	_ = ledger.Close(context.Background())
	recs, _ := store.ListUsage(context.Background(), "tenant-demo", 10)
	var sawCanceledBilling bool
	for _, rec := range recs {
		if rec.ClientCanceled && rec.Estimated && rec.TotalTokens > 0 && rec.CostMicroUSD > 0 {
			sawCanceledBilling = true
		}
	}
	if !sawCanceledBilling {
		t.Fatalf("expected fallback billing record for canceled stream to prevent freeloading; recs=%+v", recs)
	}
}

func TestGatewayChunkIdleTimeoutMidStreamNoFallback(t *testing.T) {
	mockSrv := mockllm.NewServer()
	mockSrv.SetConfig(mockllm.FaultConfig{ChunkDelayMs: 250, EmbeddingDim: 16})
	mockTS := httptest.NewServer(mockSrv)
	defer mockTS.Close()

	store := memrepo.NewStore()
	ledger := billing.NewAsyncLedger(store, nil, nil, 64, 4, 10*time.Millisecond)
	defer func() { _ = ledger.Close(context.Background()) }()

	router := NewWeightedRouter([]domain.ProviderConfig{
		{Name: "mock-primary", BaseURL: mockTS.URL + "/primary", Priority: 1, Weight: 100, TTFTTimeout: 1 * time.Second, Cooldown: 5 * time.Second},
		{Name: "mock-backup", BaseURL: mockTS.URL + "/backup", Priority: 2, Weight: 100, TTFTTimeout: 1 * time.Second, Cooldown: 5 * time.Second},
	})
	eng := NewEngine(router, ratelimit.NewMemoryLimiter(), ledger, nil, nil, EngineConfig{
		DefaultMaxTokens: 100,
		ChunkIdleTimeout: 80 * time.Millisecond, // 小于 mock 帧间延迟 250ms，触发首字节后帧间静默超时
	})

	identity := domain.AuthIdentity{
		Tenant: domain.Tenant{ID: "tenant-demo", RPMLimit: 100, TPMLimit: 50000, IsActive: true},
		APIKey: domain.APIKey{ID: 1, TenantID: "tenant-demo", IsActive: true},
	}
	gwTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		eng.HandleChatCompletions(w, r, identity)
	}))
	defer gwTS.Close()

	req, _ := http.NewRequest(http.MethodPost, gwTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"slow chunks"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mock-Chunk-Count", "5")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("req failed: %v", err)
	}
	defer resp.Body.Close()

	var sb strings.Builder
	reader := bufio.NewReader(resp.Body)
	for {
		line, rErr := reader.ReadString('\n')
		sb.WriteString(line)
		if rErr != nil {
			break
		}
	}

	if !strings.Contains(sb.String(), "upstream chunk idle timeout") {
		t.Fatalf("expected structured SSE chunk idle timeout error frame, got: %s", sb.String())
	}
	// 首字节已发出后，绝对不能偷偷切换到 backup！
	if mockSrv.Stats().Backup.ChatRequests != 0 {
		t.Fatalf("mid-stream idle timeout must NEVER fallback to backup, got %d backup calls", mockSrv.Stats().Backup.ChatRequests)
	}
}
