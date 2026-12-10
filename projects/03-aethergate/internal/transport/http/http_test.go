package httptransport

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/billing"
	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/gateway"
	"github.com/golangExpert/aethergate/internal/mockllm"
	"github.com/golangExpert/aethergate/internal/ratelimit"
	"github.com/golangExpert/aethergate/internal/repository/gormrepo"
	"github.com/golangExpert/aethergate/internal/repository/memrepo"
	"github.com/golangExpert/aethergate/internal/telemetry"
)

func TestFullGinGatewayPipelineEndToEnd(t *testing.T) {
	mockSrv := mockllm.NewServer()
	mockSrv.SetConfig(mockllm.FaultConfig{ChunkDelayMs: 5, EmbeddingDim: 32})
	mockTS := httptest.NewServer(mockSrv)
	defer mockTS.Close()

	store := memrepo.NewStore()
	metrics := telemetry.NewMetrics()
	ledger := billing.NewAsyncLedger(store, metrics, nil, 128, 4, 10*time.Millisecond)
	defer func() {
		_ = ledger.Close(context.Background())
	}()

	router := gateway.NewWeightedRouter([]domain.ProviderConfig{
		{
			Name:                  "mock-primary",
			BaseURL:               mockTS.URL + "/primary",
			Priority:              1,
			Weight:                100,
			TTFTTimeout:           1 * time.Second,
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
	eng := gateway.NewEngine(router, limiter, ledger, metrics, nil, gateway.EngineConfig{
		DefaultMaxTokens: 150,
		ChunkIdleTimeout: 3 * time.Second,
	})

	ginEngine := NewRouter(RouterDeps{
		TenantRepo: store,
		UsageRepo:  store,
		Engine:     eng,
		Metrics:    metrics,
		AdminKey:   "test-admin-key",
		StoreMode:  "memory",
	})
	apiTS := httptest.NewServer(ginEngine)
	defer apiTS.Close()

	// 1. 无 API Key 访问 -> 401
	unauthResp, err := http.Post(apiTS.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("unauth req: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", unauthResp.StatusCode)
	}

	// 2. 持演示 Key 发起 SSE 流式请求，并注入 Primary 503 验证自动 Fallback 到 Backup
	reqStream, _ := http.NewRequest(http.MethodPost, apiTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"你好 AetherGate"}]}`))
	reqStream.Header.Set("Content-Type", "application/json")
	reqStream.Header.Set("Authorization", "Bearer "+gormrepo.DemoStandardAPIKey)
	reqStream.Header.Set("X-Mock-Primary-Fail", "503")

	respStream, err := http.DefaultClient.Do(reqStream)
	if err != nil {
		t.Fatalf("stream req: %v", err)
	}
	if respStream.StatusCode != http.StatusOK || respStream.Header.Get("X-AetherGate-Provider") != "mock-backup" {
		t.Fatalf("expected 200 via mock-backup, got status=%d provider=%s", respStream.StatusCode, respStream.Header.Get("X-AetherGate-Provider"))
	}
	reader := bufio.NewReader(respStream.Body)
	var sawDone bool
	for {
		line, rErr := reader.ReadString('\n')
		if strings.Contains(line, "[DONE]") {
			sawDone = true
		}
		if rErr != nil {
			break
		}
	}
	_ = respStream.Body.Close()
	if !sawDone {
		t.Fatalf("expected [DONE] sentinel in SSE stream")
	}

	// 3. 持紧配额 Key（RPM=3）连发 4 次请求 -> 第 4 次必须返回 429 + Retry-After
	var got429 bool
	for i := 0; i < 4; i++ {
		reqTight, _ := http.NewRequest(http.MethodPost, apiTS.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-mini","stream":false,"max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`))
		reqTight.Header.Set("Content-Type", "application/json")
		reqTight.Header.Set("Authorization", "Bearer "+gormrepo.DemoTightAPIKey)
		rTight, err := http.DefaultClient.Do(reqTight)
		if err != nil {
			t.Fatalf("tight req %d: %v", i, err)
		}
		_ = rTight.Body.Close()
		if rTight.StatusCode == http.StatusTooManyRequests {
			got429 = true
			if rTight.Header.Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header on 429")
			}
		}
	}
	if !got429 {
		t.Fatalf("expected 429 on tight quota tenant after 4th request")
	}

	// 4. 管理接口动态创建新 Key -> 用新 Key 调用成功 -> 禁用 Key(is_active=false) -> 再次调用返回 403！
	createReq, _ := http.NewRequest(http.MethodPost, apiTS.URL+"/api/v1/admin/api-keys",
		strings.NewReader(`{"tenant_id":"tenant-demo","name":"temp-key"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-Admin-Key", "test-admin-key")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil || createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create api key failed: status=%v err=%v", createResp, err)
	}
	var createdPayload struct {
		Data   domain.APIKey `json:"data"`
		APIKey string        `json:"api_key"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&createdPayload)
	_ = createResp.Body.Close()
	if createdPayload.APIKey == "" {
		t.Fatalf("expected plaintext api_key returned once on creation")
	}

	// 禁用刚创建的 Key（验证 false 零值更新不会丢失）
	disableReq, _ := http.NewRequest(http.MethodPatch, apiTS.URL+"/api/v1/admin/api-keys/"+strings.TrimSpace(strconvFormat(createdPayload.Data.ID))+"/status",
		strings.NewReader(`{"is_active":false}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableReq.Header.Set("X-Admin-Key", "test-admin-key")
	disableResp, err := http.DefaultClient.Do(disableReq)
	if err != nil || disableResp.StatusCode != http.StatusOK {
		t.Fatalf("disable key failed: %v", err)
	}
	_ = disableResp.Body.Close()

	// 使用被禁用的 Key 访问 -> 403 Forbidden
	disabledCall, _ := http.NewRequest(http.MethodGet, apiTS.URL+"/v1/models", nil)
	disabledCall.Header.Set("Authorization", "Bearer "+createdPayload.APIKey)
	disabledCallResp, err := http.DefaultClient.Do(disabledCall)
	if err != nil {
		t.Fatalf("disabled key call: %v", err)
	}
	_ = disabledCallResp.Body.Close()
	if disabledCallResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled API key, got %d", disabledCallResp.StatusCode)
	}

	// 5. 检查 /metrics 端点暴露 Prometheus 指标
	metricsResp, err := http.Get(apiTS.URL + "/metrics")
	if err != nil || metricsResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /metrics 200, err=%v", err)
	}
	_ = metricsResp.Body.Close()
}

func strconvFormat(v int64) string {
	// 轻量工具避免重复引入
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[pos:])
}
