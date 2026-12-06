package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"example.com/flashflow-v1/internal/auth"
	"example.com/flashflow-v1/internal/domain"
	"example.com/flashflow-v1/internal/metrics"
	"example.com/flashflow-v1/internal/service"
)

type stubAuthUC struct{}

func (stubAuthUC) Register(context.Context, string, string, string) (service.AuthResult, error) {
	return service.AuthResult{}, nil
}
func (stubAuthUC) Login(context.Context, string, string) (service.AuthResult, error) {
	return service.AuthResult{}, domain.ErrInvalidCredentials
}
func (stubAuthUC) Refresh(context.Context, string) (auth.TokenPair, error) {
	return auth.TokenPair{}, nil
}
func (stubAuthUC) Logout(context.Context, *auth.Claims, string) error { return nil }
func (stubAuthUC) GetProfile(_ context.Context, uid int64) (domain.User, error) {
	return domain.User{ID: uid, Email: "demo@flashflow.dev", Role: domain.RoleUser}, nil
}

type stubProductUC struct{}

func (stubProductUC) GetByID(_ context.Context, id int64) (domain.ProductWithStock, error) {
	if id == 9999 {
		return domain.ProductWithStock{}, domain.ErrProductNotFound
	}
	return domain.ProductWithStock{ID: id, SKU: "FLASH-001", Name: "Phone", PriceCents: 499900, AvailableStock: 50}, nil
}
func (stubProductUC) ListCursor(context.Context, int64, int32) (service.ProductPage, error) {
	return service.ProductPage{Items: []domain.ProductWithStock{}}, nil
}
func (stubProductUC) Create(_ context.Context, in service.CreateProductInput) (domain.ProductWithStock, error) {
	return domain.ProductWithStock{ID: 10, SKU: in.SKU, Name: in.Name, PriceCents: in.PriceCents, AvailableStock: in.InitialStock}, nil
}
func (stubProductUC) ResetStock(_ context.Context, id int64, stock int32, _ bool) (domain.ProductWithStock, error) {
	return domain.ProductWithStock{ID: id, AvailableStock: stock}, nil
}
func (stubProductUC) GetOrderStats(_ context.Context, id int64) (domain.ProductOrderStats, error) {
	return domain.ProductOrderStats{ProductID: id, TotalStock: 50, AvailableStock: 0, OrderCount: 50, TotalSold: 50}, nil
}

type stubOrderUC struct{}

func (stubOrderUC) PlaceSeckillOrder(_ context.Context, in service.PlaceSeckillInput) (service.SeckillResult, error) {
	return service.SeckillResult{
		Order: domain.Order{ID: 1, OrderNo: "FF-001", UserID: in.UserID, ProductID: in.ProductID, Quantity: in.Quantity},
		Mode:  domain.SeckillModePessimistic,
	}, nil
}
func (stubOrderUC) GetOrderByID(_ context.Context, _ int64, _ string, _ int64) (domain.Order, error) {
	return domain.Order{}, domain.ErrForbidden
}
func (stubOrderUC) ListUserOrdersCursor(context.Context, int64, int64, int32) (service.OrderPage, error) {
	return service.OrderPage{Items: []domain.Order{}}, nil
}

func TestRouterAuthRBACEnvelopeAndMetrics(t *testing.T) {
	store := auth.NewMemoryTokenStore()
	tokenMgr, err := auth.NewManager("flashflow-router-test-secret-32-bytes-minimum!", 15*time.Minute, 24*time.Hour, store)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	prom := metrics.New(nil)
	router := NewRouter(RouterDeps{
		Metrics:        prom,
		TokenManager:   tokenMgr,
		AuthUseCase:    stubAuthUC{},
		ProductUseCase: stubProductUC{},
		OrderUseCase:   stubOrderUC{},
		CORSOrigins:    []string{"http://localhost:5173"},
	})

	// 1. 公开商品详情查询 -> 200 OK 且带 X-Request-ID
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/products/1", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatalf("expected X-Request-ID header")
	}

	// 2. 不存在的商品 -> 404 PRODUCT_NOT_FOUND
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/products/9999", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	var env Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != "PRODUCT_NOT_FOUND" {
		t.Fatalf("unexpected envelope: %+v err=%v", env, err)
	}

	// 3. 未登录调用秒杀 -> 401 UNAUTHORIZED
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/orders/seckill", bytes.NewBufferString(`{"product_id":1,"quantity":1}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 4. 普通用户调用管理员接口 -> 403 FORBIDDEN（验证认证 401 vs 授权 403 边界）
	userPair, err := tokenMgr.IssuePair(context.Background(), 2, domain.RoleUser)
	if err != nil {
		t.Fatalf("issue user pair: %v", err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/products", bytes.NewBufferString(`{"sku":"NEW-001","name":"Keyboard","price_cents":19900,"initial_stock":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+userPair.AccessToken)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user accessing admin route, got %d", rec.Code)
	}

	// 5. 管理员调用创建商品 -> 201 Created
	adminPair, err := tokenMgr.IssuePair(context.Background(), 1, domain.RoleAdmin)
	if err != nil {
		t.Fatalf("issue admin pair: %v", err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/products", bytes.NewBufferString(`{"sku":"NEW-001","name":"Keyboard","price_cents":19900,"initial_stock":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminPair.AccessToken)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for admin create product, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Prometheus /metrics 必须包含 Grafana 看板依赖的核心指标名称
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /metrics, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, metricName := range []string{
		"http_requests_total",
		"http_request_duration_seconds_bucket",
		"go_goroutines",
		"go_memstats_heap_alloc_bytes",
	} {
		if !strings.Contains(body, metricName) {
			t.Fatalf("expected /metrics to expose %q", metricName)
		}
	}
}
