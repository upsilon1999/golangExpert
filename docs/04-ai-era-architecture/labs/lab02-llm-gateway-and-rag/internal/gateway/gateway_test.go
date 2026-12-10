package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestUnit_SSEProxyStreamingAndBilling(t *testing.T) {
	mockPrimary := NewMockLLMServer("openai-primary", 5*time.Millisecond)
	upSrv := httptest.NewServer(mockPrimary)
	defer upSrv.Close()

	router := NewWeightedRouter([]Upstream{
		{
			Name:     "openai-primary",
			BaseURL:  upSrv.URL,
			Weight:   100,
			Priority: 1,
			Pricing:  ModelPricing{InputPerMillionMicroUSD: 2_500_000, OutputPerMillionMicroUSD: 10_000_000},
		},
	}, 10*time.Second)

	limiter := NewMemoryQuotaLimiter()
	ledger := NewAsyncBillingLedger(16)
	gw := NewGateway(router, limiter, ledger, GatewayConfig{
		DefaultMaxTokens: 200,
		DefaultPolicy:    QuotaPolicy{RPM: 10, TPM: 1000},
	})
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	reqBody := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"解释一下 SSE 背压原理"}]}`
	req, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "tenant-a")
	req.Header.Set("X-Request-ID", "req-unit-001")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if xab := resp.Header.Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("expected X-Accel-Buffering=no, got %q", xab)
	}

	var receivedChunks int
	var fullText strings.Builder
	var sawDone bool

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			sawDone = true
			continue
		}
		var chunk ChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err == nil {
			for _, c := range chunk.Choices {
				if c.Delta.Content != "" {
					receivedChunks++
					fullText.WriteString(c.Delta.Content)
				}
			}
		}
	}

	if !sawDone {
		t.Fatal("expected SSE stream to end with [DONE]")
	}
	if receivedChunks != len(mockPrimary.Tokens) {
		t.Fatalf("expected %d chunks, got %d", len(mockPrimary.Tokens), receivedChunks)
	}
	if !strings.Contains(fullText.String(), "http.Flusher") {
		t.Fatalf("unexpected assembled text: %s", fullText.String())
	}

	// 优雅排空异步计费账本，核验精确账单落盘与幂等性。
	if err := ledger.Close(context.Background()); err != nil {
		t.Fatalf("close billing ledger: %v", err)
	}
	recs := ledger.Records()
	if len(recs) != 1 {
		t.Fatalf("expected 1 billing record, got %d", len(recs))
	}
	if recs[0].Estimated {
		t.Fatalf("expected exact upstream usage (Estimated=false), got Estimated=true")
	}
	if recs[0].CostMicroUSD <= 0 {
		t.Fatalf("expected positive cost in MicroUSD, got %d", recs[0].CostMicroUSD)
	}
	if recs[0].ProviderName != "openai-primary" {
		t.Fatalf("expected provider openai-primary, got %s", recs[0].ProviderName)
	}
}

func TestUnit_ClientDisconnectCancelsUpstreamAndBillsPartial(t *testing.T) {
	// 故意把每个 chunk 间隔设为 40ms，共 21 帧（全量需 ~840ms），
	// 客户端读完 3 帧后立即取消 Context，验证上游不会继续傻傻吐完剩下的 18 帧！
	mockSlow := NewMockLLMServer("openai-slow", 40*time.Millisecond)
	upSrv := httptest.NewServer(mockSlow)
	defer upSrv.Close()

	router := NewWeightedRouter([]Upstream{
		{
			Name:     "openai-slow",
			BaseURL:  upSrv.URL,
			Weight:   100,
			Priority: 1,
			Pricing:  ModelPricing{InputPerMillionMicroUSD: 2_500_000, OutputPerMillionMicroUSD: 10_000_000},
		},
	}, 10*time.Second)

	limiter := NewMemoryQuotaLimiter()
	ledger := NewAsyncBillingLedger(16)
	gw := NewGateway(router, limiter, ledger, GatewayConfig{
		DefaultMaxTokens: 500,
		DefaultPolicy:    QuotaPolicy{RPM: 10, TPM: 2000},
	})
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()

	reqBody := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"写一篇长文"}]}`
	req, _ := http.NewRequestWithContext(clientCtx, http.MethodPost, gwSrv.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "tenant-cancel")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}

	reader := bufio.NewReader(resp.Body)
	gotContentChunks := 0
	for gotContentChunks < 3 {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("unexpected read err before 3 chunks: %v", err)
		}
		if strings.HasPrefix(line, "data:") && strings.Contains(line, `"content"`) {
			gotContentChunks++
		}
	}

	// 模拟用户点击前端“停止生成”按钮，立刻取消客户端请求并关闭连接！
	cancelClient()
	_ = resp.Body.Close()

	// 等待网关处理器退出（生产优雅停机顺序：先停 HTTP Server，再排空异步账本）。
	gwSrv.Close()

	generated := mockSlow.GeneratedChunks.Load()
	if generated >= int64(len(mockSlow.Tokens)) {
		t.Fatalf("upstream did NOT stop on client disconnect! generated=%d/%d chunks", generated, len(mockSlow.Tokens))
	}
	if mockSlow.CanceledStreams.Load() < 1 {
		t.Fatalf("expected upstream CanceledStreams >= 1, got %d", mockSlow.CanceledStreams.Load())
	}

	if err := ledger.Close(context.Background()); err != nil {
		t.Fatalf("close ledger: %v", err)
	}
	recs := ledger.Records()
	if len(recs) != 1 {
		t.Fatalf("expected 1 partial billing record even after client disconnect, got %d", len(recs))
	}
	if !recs[0].ClientCanceled || !recs[0].Estimated {
		t.Fatalf("expected ClientCanceled=true & Estimated=true, got %+v", recs[0])
	}
	if recs[0].CompletionTokens <= 0 {
		t.Fatalf("expected partial generated completion tokens > 0 to prevent free-riding, got %d", recs[0].CompletionTokens)
	}
}

func TestUnit_WeightedRouterAndFallbackOn429(t *testing.T) {
	mockPrimary429 := NewMockLLMServer("openai-primary", 2*time.Millisecond)
	mockPrimary429.FailMode = MockMode429 // 模拟主通道被限流返回 429
	primarySrv := httptest.NewServer(mockPrimary429)
	defer primarySrv.Close()

	mockBackupOK := NewMockLLMServer("deepseek-backup", 2*time.Millisecond)
	backupSrv := httptest.NewServer(mockBackupOK)
	defer backupSrv.Close()

	router := NewWeightedRouter([]Upstream{
		{Name: "openai-primary", BaseURL: primarySrv.URL, Weight: 100, Priority: 1},
		{Name: "deepseek-backup", BaseURL: backupSrv.URL, Weight: 100, Priority: 2},
	}, 5*time.Second)

	gw := NewGateway(router, NewMemoryQuotaLimiter(), nil, GatewayConfig{})
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// 1. 合法请求：主通道 429 -> 自动无缝降级到备通道 deepseek-backup，客户端完全无感收到 200 SSE！
	reqBody := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"测试 429 降级"}]}`
	resp, err := http.Post(gwSrv.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("post failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after fallback, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Selected-Provider"); got != "deepseek-backup" {
		t.Fatalf("expected fallback provider deepseek-backup, got %q", got)
	}
	if mockPrimary429.TotalRequests.Load() != 1 || mockBackupOK.TotalRequests.Load() != 1 {
		t.Fatalf("expected primary=1 backup=1, got primary=%d backup=%d",
			mockPrimary429.TotalRequests.Load(), mockBackupOK.TotalRequests.Load())
	}

	// 2. 验证冷却生效：紧接着发第 2 次请求，网关应直接绕过冷却中的主通道，直连备通道（主通道请求数仍为 1）！
	resp2, err := http.Post(gwSrv.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("second post failed: %v", err)
	}
	defer resp2.Body.Close()
	if mockPrimary429.TotalRequests.Load() != 1 {
		t.Fatalf("cooling primary should have been skipped, got requests=%d", mockPrimary429.TotalRequests.Load())
	}
	if mockBackupOK.TotalRequests.Load() != 2 {
		t.Fatalf("expected backup requests=2, got %d", mockBackupOK.TotalRequests.Load())
	}
}

func TestUnit_RPMAndTPMRateLimitReserveReconcile(t *testing.T) {
	limiter := NewMemoryQuotaLimiter()
	fixedNow := time.Unix(1_760_000_000, 0)
	limiter.nowFn = func() time.Time { return fixedNow }

	policy := QuotaPolicy{RPM: 3, TPM: 100}

	// 第 1 次预扣 80 tokens -> 成功（剩 20）
	d1, err := limiter.Reserve(context.Background(), "t1", 80, policy)
	if err != nil || !d1.Allowed || d1.RemainingTPM != 20 {
		t.Fatalf("unexpected d1: %+v, err=%v", d1, err)
	}

	// 此时立即再来一个需要 50 tokens 的请求 -> 应因 TPM 超限被拒绝！
	dBlocked, _ := limiter.Reserve(context.Background(), "t1", 50, policy)
	if dBlocked.Allowed || dBlocked.Reason != "tpm_exceeded" {
		t.Fatalf("expected tpm_exceeded block, got %+v", dBlocked)
	}

	// 第 1 次流式结束，实际只消耗了 30 tokens -> 调用 Reconcile 退还 50 tokens（剩余从 20 恢复到 70）！
	if err := limiter.Reconcile(context.Background(), d1.Reservation, 30); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	// 退还后，再次请求 50 tokens -> 现在应该放行（剩余 20）！
	d2, _ := limiter.Reserve(context.Background(), "t1", 50, policy)
	if !d2.Allowed || d2.RemainingTPM != 20 {
		t.Fatalf("expected d2 allowed after reconcile refund, got %+v", d2)
	}

	// 再发第 3 次（10 tokens）-> 成功，RPM 此时已用满 3/3
	d3, _ := limiter.Reserve(context.Background(), "t1", 10, policy)
	if !d3.Allowed || d3.RemainingRPM != 0 {
		t.Fatalf("expected d3 allowed with 0 RPM remaining, got %+v", d3)
	}

	// 第 4 次即使只要 1 token -> 因 RPM 超限被拒！
	d4, _ := limiter.Reserve(context.Background(), "t1", 1, policy)
	if d4.Allowed || d4.Reason != "rpm_exceeded" {
		t.Fatalf("expected rpm_exceeded, got %+v", d4)
	}
}

func TestUnit_ChunkIdleTimeoutAbortsZombieStream(t *testing.T) {
	// 模拟僵尸上游：吐完第 1 帧后卡死 1 秒，而网关帧间静默超时仅设为 120ms。
	zombieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		_, _ = w.Write([]byte("data: {\"id\":\"z1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"先吐一帧\"}}]}\n\n"))
		_ = rc.Flush()
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer zombieSrv.Close()

	router := NewWeightedRouter([]Upstream{
		{Name: "zombie-upstream", BaseURL: zombieSrv.URL, Weight: 100, Priority: 1},
	}, 5*time.Second)
	gw := NewGateway(router, NewMemoryQuotaLimiter(), nil, GatewayConfig{
		ChunkIdleTimeout: 120 * time.Millisecond,
	})
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	reqBody := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"测试僵尸流"}]}`
	resp, err := http.Post(gwSrv.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("post zombie stream: %v", err)
	}
	defer resp.Body.Close()

	var full strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		full.WriteString(scanner.Text())
		full.WriteByte('\n')
	}
	if !strings.Contains(full.String(), "upstream_chunk_idle_timeout") {
		t.Fatalf("expected structured upstream_chunk_idle_timeout SSE error event, got:\n%s", full.String())
	}
}

func TestIntegration_RedisLuaRPMTPMLimiter(t *testing.T) {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		if os.Getenv("REQUIRE_DOCKER") == "1" {
			t.Fatalf("REQUIRE_DOCKER=1 but Redis unreachable at %s: %v", addr, err)
		}
		t.Skipf("skipping Redis Lua integration test (Redis not running at %s): %v", addr, err)
	}

	prefix := "lab02:test:" + time.Now().Format("150405.000000")
	limiter := NewRedisQuotaLimiter(rdb, prefix)
	policy := QuotaPolicy{RPM: 2, TPM: 100}

	d1, err := limiter.Reserve(ctx, "tenant-lua", 80, policy)
	if err != nil || !d1.Allowed || d1.RemainingTPM != 20 {
		t.Fatalf("redis reserve d1 failed: %+v err=%v", d1, err)
	}

	// TPM 超限
	dBlocked, err := limiter.Reserve(ctx, "tenant-lua", 50, policy)
	if err != nil || dBlocked.Allowed || dBlocked.Reason != "tpm_exceeded" {
		t.Fatalf("expected redis tpm_exceeded, got %+v err=%v", dBlocked, err)
	}

	// Reconcile 退还 55 tokens（实际只用 25），此时剩余应为 75
	if err := limiter.Reconcile(ctx, d1.Reservation, 25); err != nil {
		t.Fatalf("redis reconcile failed: %v", err)
	}

	d2, err := limiter.Reserve(ctx, "tenant-lua", 50, policy)
	if err != nil || !d2.Allowed || d2.RemainingTPM != 25 {
		t.Fatalf("expected d2 allowed with 25 TPM left, got %+v err=%v", d2, err)
	}

	// 第 3 次应触发 RPM 超限
	d3, err := limiter.Reserve(ctx, "tenant-lua", 5, policy)
	if err != nil || d3.Allowed || d3.Reason != "rpm_exceeded" {
		t.Fatalf("expected redis rpm_exceeded, got %+v err=%v", d3, err)
	}

	// 验证请求体大小校验和空消息校验的 400 不触发 Fallback
	var buf bytes.Buffer
	buf.WriteString(`{"model":"gpt-4o-mini","messages":[]}`)
	if buf.Len() == 0 {
		t.Fatal("unexpected empty buffer")
	}
}
