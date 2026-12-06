package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"example.com/gopulse/internal/client"
)

func TestConfig_Validate(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name:    "missing_url",
			cfg:     Config{Concurrency: 5, TotalRequests: 10},
			wantErr: true,
		},
		{
			name:    "invalid_concurrency",
			cfg:     Config{Request: client.RequestSpec{URL: "http://127.0.0.1"}, Concurrency: 0, TotalRequests: 10},
			wantErr: true,
		},
		{
			name:    "missing_count_and_duration",
			cfg:     Config{Request: client.RequestSpec{URL: "http://127.0.0.1"}, Concurrency: 5},
			wantErr: true,
		},
		{
			name:    "negative_rate",
			cfg:     Config{Request: client.RequestSpec{URL: "http://127.0.0.1"}, Concurrency: 5, TotalRequests: 10, RateLimit: -1},
			wantErr: true,
		},
		{
			name:    "valid_count_mode",
			cfg:     Config{Request: client.RequestSpec{URL: "http://127.0.0.1"}, Concurrency: 5, TotalRequests: 10},
			wantErr: false,
		},
		{
			name:    "valid_duration_mode",
			cfg:     Config{Request: client.RequestSpec{URL: "http://127.0.0.1"}, Concurrency: 5, Duration: time.Second},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestRunner_CountModeAndStatusDistribution(t *testing.T) {
	var seq atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seq.Add(1)%10 == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("err"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello-gopulse"))
	}))
	t.Cleanup(srv.Close)

	httpClient := client.New(client.DefaultConfig(10))
	t.Cleanup(httpClient.CloseIdleConnections)

	runner := NewRunner(httpClient)
	summary, err := runner.Run(context.Background(), Config{
		Request:       client.RequestSpec{Method: http.MethodGet, URL: srv.URL},
		Concurrency:   10,
		TotalRequests: 100,
		UseResultPool: true,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if summary.Interrupted {
		t.Fatal("expected Interrupted=false for normal completion")
	}
	if summary.TotalRequests != 100 {
		t.Fatalf("TotalRequests = %d, want 100", summary.TotalRequests)
	}
	if summary.SuccessRequests != 90 || summary.HTTPFailRequests != 10 {
		t.Fatalf("unexpected success/fail split: success=%d httpFail=%d", summary.SuccessRequests, summary.HTTPFailRequests)
	}
	if summary.StatusCodes[200] != 90 || summary.StatusCodes[500] != 10 {
		t.Fatalf("unexpected status distribution: %+v", summary.StatusCodes)
	}
}

func TestRunner_DurationAndRateLimitMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	httpClient := client.New(client.DefaultConfig(4))
	t.Cleanup(httpClient.CloseIdleConnections)

	runner := NewRunner(httpClient)
	summary, err := runner.Run(context.Background(), Config{
		Request:       client.RequestSpec{Method: http.MethodGet, URL: srv.URL},
		Concurrency:   4,
		Duration:      200 * time.Millisecond,
		RateLimit:     50, // 50 QPS * 0.2s ≈ 10~12 次请求
		RateBurst:     1,
		UseResultPool: true,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if summary.Interrupted {
		t.Fatal("expected Interrupted=false when duration expires normally")
	}
	if summary.TotalRequests < 5 || summary.TotalRequests > 20 {
		t.Fatalf("expected ~10 requests under 50 QPS for 200ms, got %d", summary.TotalRequests)
	}
}

// TestRunner_GracefulShutdownZeroGoroutineLeak 模拟 Ctrl+C 取消父 Context，
// 验证：1) 调度器立刻停止派发并快速返回阶段报告；2) 标记 Interrupted=true；3) 零 Goroutine 泄漏。
func TestRunner_GracefulShutdownZeroGoroutineLeak(t *testing.T) {
	var handled atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled.Add(1)
		timer := time.NewTimer(15 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		case <-r.Context().Done():
			return
		}
	}))
	t.Cleanup(srv.Close)

	httpClient := client.New(client.DefaultConfig(8))
	t.Cleanup(httpClient.CloseIdleConnections)

	// 先预热一次并记录基线协程数
	_ = httpClient.Do(context.Background(), client.RequestSpec{Method: http.MethodGet, URL: srv.URL})
	httpClient.CloseIdleConnections()
	waitForGoroutineSettle()
	baseGoroutines := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 在压测运行到大约完成几批请求后触发取消（模拟用户按下 Ctrl+C）
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for handled.Load() < 12 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()

	runner := NewRunner(httpClient)
	start := time.Now()
	summary, err := runner.Run(ctx, Config{
		Request:       client.RequestSpec{Method: http.MethodGet, URL: srv.URL},
		Concurrency:   8,
		TotalRequests: 5000, // 远大于取消前能跑完的量，确保必然在途中被中断
		UseResultPool: true,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if !summary.Interrupted {
		t.Fatal("expected summary.Interrupted=true when parent ctx is canceled")
	}
	if summary.TotalRequests == 0 || summary.TotalRequests >= 5000 {
		t.Fatalf("expected partial requests completed before interrupt, got %d", summary.TotalRequests)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("graceful shutdown took too long: %v", elapsed)
	}

	// 关闭空闲连接后，检查协程数是否回到基线附近（允许少量 runtime/httptest 后台波动 <= 2）
	httpClient.CloseIdleConnections()
	afterGoroutines := waitForGoroutinesAtMost(baseGoroutines+2, 500*time.Millisecond)
	if afterGoroutines > baseGoroutines+2 {
		t.Fatalf("potential goroutine leak detected: baseline=%d, after=%d", baseGoroutines, afterGoroutines)
	}
}

func waitForGoroutineSettle() {
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
}

func waitForGoroutinesAtMost(limit int, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for {
		runtime.GC()
		n := runtime.NumGoroutine()
		if n <= limit || time.Now().After(deadline) {
			return n
		}
		time.Sleep(15 * time.Millisecond)
	}
}
