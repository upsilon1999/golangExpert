package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"example.com/lab01b-gin-clean-arch/internal/repository/memory"
	"example.com/lab01b-gin-clean-arch/internal/service"
	"example.com/lab01b-gin-clean-arch/internal/transport/httpapi"
)

func setupTestRouter(logOut io.Writer, apiKey string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	logger := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	repo := memory.NewProductRepo()
	svc := service.NewProductService(repo)
	handler := httpapi.NewProductHandler(svc)

	return httpapi.NewRouter(httpapi.RouterDeps{
		Logger:         logger,
		ProductHandler: handler,
		AdminAPIKey:    apiKey,
		ProductionMode: false,
	})
}

func TestRouter_FullLifecycleAndErrorMapping(t *testing.T) {
	var logBuf bytes.Buffer
	router := setupTestRouter(&logBuf, "secret-dev-key")

	// 1. 缺少 X-API-Key -> 401 UNAUTHORIZED（验证 DemoAPIKeyAuthMiddleware 正确 Abort + return）
	req := httptest.NewRequest(http.MethodPost, "/api/v1/products", strings.NewReader(`{"sku":"SSD-1TB","name":"固态硬盘","price_cent":39900,"stock":10}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without API key, got %d, body=%s", rec.Code, rec.Body.String())
	}

	// 2. 参数校验失败（price_cent = 0，sku 过短）-> 400 VALIDATION_FAILED
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/products", strings.NewReader(`{"sku":"A","name":"短SKU","price_cent":0,"stock":1}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("X-API-Key", "secret-dev-key")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on validation error, got %d, body=%s", badRec.Code, badRec.Body.String())
	}
	var env httpapi.Envelope
	if err := json.Unmarshal(badRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env.Code != "VALIDATION_FAILED" {
		t.Fatalf("expected VALIDATION_FAILED, got %q", env.Code)
	}

	// 3. 合法创建商品 -> 201 Created
	goodReq := httptest.NewRequest(http.MethodPost, "/api/v1/products", strings.NewReader(`{"sku":"SSD-1TB","name":"固态硬盘","price_cent":39900,"stock":10}`))
	goodReq.Header.Set("Content-Type", "application/json")
	goodReq.Header.Set("X-API-Key", "secret-dev-key")
	goodReq.Header.Set("X-Request-ID", "gin-trace-100")
	goodRec := httptest.NewRecorder()
	router.ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d, body=%s", goodRec.Code, goodRec.Body.String())
	}

	// 4. 重复 SKU 创建 -> 409 Conflict + DUPLICATE_SKU（验证 domain.AppError 统一映射！）
	dupReq := httptest.NewRequest(http.MethodPost, "/api/v1/products", strings.NewReader(`{"sku":"ssd-1tb","name":"重复硬盘","price_cent":39900,"stock":5}`))
	dupReq.Header.Set("Content-Type", "application/json")
	dupReq.Header.Set("X-API-Key", "secret-dev-key")
	dupRec := httptest.NewRecorder()
	router.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate SKU, got %d, body=%s", dupRec.Code, dupRec.Body.String())
	}
	if !strings.Contains(dupRec.Body.String(), `"DUPLICATE_SKU"`) {
		t.Fatalf("expected DUPLICATE_SKU code, got %s", dupRec.Body.String())
	}

	// 5. 查询不存在 ID -> 404 NotFound + PRODUCT_NOT_FOUND
	notFoundReq := httptest.NewRequest(http.MethodGet, "/api/v1/products/prod-9999", nil)
	notFoundRec := httptest.NewRecorder()
	router.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d, body=%s", notFoundRec.Code, notFoundRec.Body.String())
	}

	// 6. 验证 slog 输出了路由模板 route="/api/v1/products/:id" 与 request_id
	logs := logBuf.String()
	if !strings.Contains(logs, `"request_id":"gin-trace-100"`) {
		t.Fatalf("expected request_id in slog output, got %s", logs)
	}
	if !strings.Contains(logs, `"route":"/api/v1/products/:id"`) {
		t.Fatalf("expected route template in slog output, got %s", logs)
	}
}

func TestRouter_RecoveryMiddlewareCatchesPanic(t *testing.T) {
	var logBuf bytes.Buffer
	router := setupTestRouter(&logBuf, "")
	router.GET("/api/v1/boom", func(c *gin.Context) {
		panic("unexpected nil dereference in handler")
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/boom", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic recovery, got %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"INTERNAL_ERROR"`) {
		t.Fatalf("expected unified INTERNAL_ERROR envelope, got %s", rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), `"msg":"gin_panic_recovered"`) {
		t.Fatalf("expected gin_panic_recovered log, got %s", logBuf.String())
	}
}

func TestRouter_ConcurrentAccessWithRaceDetector(t *testing.T) {
	router := setupTestRouter(io.Discard, "")

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("expected 200, got %d", rec.Code)
			}
		}()
	}
	wg.Wait()
}
