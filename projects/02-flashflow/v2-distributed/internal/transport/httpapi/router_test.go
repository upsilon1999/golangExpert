package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"example.com/flashflow-v2/internal/auth"
	"example.com/flashflow-v2/internal/domain"
	"example.com/flashflow-v2/internal/metrics"
	"example.com/flashflow-v2/internal/resilience"
	"example.com/flashflow-v2/internal/service"
)

type stubAuthUC struct{}

func (stubAuthUC) Register(context.Context, string, string, string) (service.AuthResult, error) { return service.AuthResult{}, nil }
func (stubAuthUC) Login(context.Context, string, string) (service.AuthResult, error)            { return service.AuthResult{}, nil }
func (stubAuthUC) Refresh(context.Context, string) (auth.TokenPair, error)                      { return auth.TokenPair{}, nil }
func (stubAuthUC) Logout(context.Context, *auth.Claims, string) error                           { return nil }
func (stubAuthUC) GetProfile(context.Context, int64) (domain.User, error)                       { return domain.User{}, nil }

type stubProdUC struct{}

func (stubProdUC) GetByID(context.Context, int64) (domain.ProductWithStock, error) { return domain.ProductWithStock{ID: 1}, nil }
func (stubProdUC) ListCursor(context.Context, int64, int32) (service.ProductPage, error) { return service.ProductPage{}, nil }
func (stubProdUC) Create(context.Context, service.CreateProductInput) (domain.ProductWithStock, error) { return domain.ProductWithStock{}, nil }
func (stubProdUC) ResetStock(context.Context, int64, int32, bool) (domain.ProductWithStock, error) { return domain.ProductWithStock{}, nil }
func (stubProdUC) GetV2Stats(context.Context, int64) (domain.ProductV2Stats, error) { return domain.ProductV2Stats{}, nil }

type stubOrderUC struct{}

func (stubOrderUC) PlaceSeckill(context.Context, service.PlaceSeckillInput) (service.PlaceSeckillResult, error) {
	return service.PlaceSeckillResult{
		Order: domain.Order{ID: 1, OrderNo: "FF2-TEST", Status: domain.OrderStatusPendingConfirm},
	}, nil
}
func (stubOrderUC) GetByID(context.Context, int64, string, int64) (domain.Order, error) { return domain.Order{}, nil }
func (stubOrderUC) ListMyOrders(context.Context, int64, int64, int32) (service.OrderPage, error) { return service.OrderPage{}, nil }

func TestRouter_SeckillAcceptedAndRateLimit429(t *testing.T) {
	tokMgr, err := auth.NewManager("test-secret-key-at-least-32-bytes-long!!", 15*time.Minute, time.Hour, auth.NewMemoryTokenStore())
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	pair, err := tokMgr.IssuePair(context.Background(), 2, domain.RoleUser)
	if err != nil {
		t.Fatalf("IssuePair: %v", err)
	}

	router := NewRouter(RouterDeps{
		Metrics:        metrics.New(nil),
		TokenManager:   tokMgr,
		SeckillLimiter: resilience.NewTokenBucketLimiter(0.1, 1), // 只允许 1 次突发，第 2 次立刻触发 429
		AuthUseCase:    stubAuthUC{},
		ProductUseCase: stubProdUC{},
		OrderUseCase:   stubOrderUC{},
	})

	// 1. 首次请求返回 202 Accepted
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/orders/seckill", bytes.NewBufferString(`{"product_id":1,"quantity":1}`))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	if w1.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d body=%s", w1.Code, w1.Body.String())
	}

	// 2. 紧接第 2 次请求被令牌桶限流拦截 -> 429 Too Many Requests
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/orders/seckill", bytes.NewBufferString(`{"product_id":1,"quantity":1}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests, got %d body=%s", w2.Code, w2.Body.String())
	}

	// 3. 普通用户访问管理员接口 -> 403 Forbidden
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/admin/products/1/stats", nil)
	reqAdmin.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	wAdmin := httptest.NewRecorder()
	router.ServeHTTP(wAdmin, reqAdmin)
	if wAdmin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %d", wAdmin.Code)
	}
}
