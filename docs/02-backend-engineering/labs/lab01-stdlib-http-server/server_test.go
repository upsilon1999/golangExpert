package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
}

func TestOnionMiddlewareOrderAndCRUD(t *testing.T) {
	var logBuf bytes.Buffer
	logger := newTestLogger(&logBuf)
	store := NewItemStore()
	handler := NewHandler(store, logger, 2*time.Second)

	// 1. 测试 POST 创建商品
	createBody := `{"name":"机械键盘","price_cent":49900}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/items", strings.NewReader(createBody))
	req.Header.Set("X-Request-ID", "trace-demo-001")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d, body=%s", rec.Code, rec.Body.String())
	}
	if gotID := rec.Header().Get("X-Request-ID"); gotID != "trace-demo-001" {
		t.Fatalf("expected X-Request-ID trace-demo-001, got %q", gotID)
	}

	var createResp struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	if createResp.Item.ID != "item-3" || createResp.Item.Name != "机械键盘" {
		t.Fatalf("unexpected created item: %+v", createResp.Item)
	}

	// 2. 测试 Go 1.22+ 路径参数 GET /api/v1/items/{id}
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/items/item-3", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)

	if getRec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", getRec.Code)
	}

	// 3. 验证 AccessLogMiddleware 输出了包含 request_id 和 status=201 的结构化日志
	logs := logBuf.String()
	if !strings.Contains(logs, `"request_id":"trace-demo-001"`) || !strings.Contains(logs, `"status":201`) {
		t.Fatalf("expected structured access log with request_id and status 201, got: %s", logs)
	}
}

func TestRecoveryMiddlewareCatchesPanicAndLogs500(t *testing.T) {
	var logBuf bytes.Buffer
	logger := newTestLogger(&logBuf)
	handler := NewHandler(NewItemStore(), logger, 2*time.Second)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/panic", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected status 500 after panic recovery, got %d", rec.Code)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, `"msg":"http_panic_recovered"`) {
		t.Fatalf("expected panic recovery log, got: %s", logs)
	}
	// 验证外层 AccessLogMiddleware 同样精准抓到了 Recovery 写出的 500 状态码
	if !strings.Contains(logs, `"status":500`) {
		t.Fatalf("expected access log status 500, got: %s", logs)
	}
}

func TestRequestTimeoutCancelsSlowHandler(t *testing.T) {
	var logBuf bytes.Buffer
	logger := newTestLogger(&logBuf)
	// 给请求超时中间件设置 80ms，慢接口尝试睡 500ms -> 必然触发 504 超时取消
	handler := NewHandler(NewItemStore(), logger, 80*time.Millisecond)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/slow?delay_ms=500", nil)
	rec := httptest.NewRecorder()

	start := time.Now()
	handler.ServeHTTP(rec, req)
	elapsed := time.Since(start)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected status 504 on timeout, got %d, body=%s", rec.Code, rec.Body.String())
	}
	if elapsed > 350*time.Millisecond {
		t.Fatalf("expected fast cancellation near 80ms, took %v", elapsed)
	}
}

func TestStatusRecorderPreservesFlusherForStreaming(t *testing.T) {
	var logBuf bytes.Buffer
	logger := newTestLogger(&logBuf)
	handler := NewHandler(NewItemStore(), logger, 2*time.Second)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !rec.Flushed {
		t.Fatalf("expected Flusher to be invoked through statusRecorder wrapper")
	}
	if !strings.Contains(rec.Body.String(), "data: chunk-3") {
		t.Fatalf("unexpected stream body: %q", rec.Body.String())
	}
}

func TestConcurrentCRUDWithRaceDetector(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewHandler(NewItemStore(), logger, 2*time.Second)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/items", strings.NewReader(`{"name":"并发商品","price_cent":100}`))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Errorf("expected 201, got %d", rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/items", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("expected 200, got %d", rec.Code)
			}
		}()
	}
	wg.Wait()
}

func TestGracefulShutdownWaitsForInFlightRequest(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := DefaultServerConfig()
	cfg.RequestTimeout = 3 * time.Second
	cfg.ShutdownTimeout = 2 * time.Second

	handler := NewHandler(NewItemStore(), logger, cfg.RequestTimeout)
	srv := NewHTTPServer(cfg, handler)

	// 监听本机随机空闲端口（127.0.0.1:0），避免与真实 8080 端口冲突
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	serverCtx, triggerShutdown := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- ServeWithGracefulShutdown(serverCtx, ln, srv, cfg.ShutdownTimeout, logger)
	}()

	// 发起一个耗时 250ms 的在途慢请求
	respCh := make(chan int, 1)
	errCh := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String() + "/api/v1/slow?delay_ms=250")
		if err != nil {
			errCh <- err
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		respCh <- resp.StatusCode
	}()

	// 等待 50ms 确保慢请求已进入服务器处理中，此时触发优雅停机！
	time.Sleep(50 * time.Millisecond)
	triggerShutdown()

	// 验收标准 1：在途慢请求绝不能被腰斩报错，必须完整返回 200 OK！
	select {
	case err := <-errCh:
		t.Fatalf("in-flight request failed during graceful shutdown: %v", err)
	case status := <-respCh:
		if status != http.StatusOK {
			t.Fatalf("expected in-flight request to return 200, got %d", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight request")
	}

	// 验收标准 2：服务器必须无报错干净退出
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatalf("expected clean server shutdown, got error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server shutdown")
	}
}

func TestHTTPClientConnectionReuseVsBodyDrainLeak(t *testing.T) {
	// 启动一个返回 512KB 响应体的本地测试服务：
	// 512KB 大于 Go net/http 内部 Close 兜底排空阈值 maxPostCloseReadBytes (256KB)，
	// 可稳定复现“只读一小段就 Close 导致 Keep-Alive 退化为短连接”的真实线上现象！
	payload := strings.Repeat("A", 512*1024)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, payload)
	}))
	defer ts.Close()
	// 注意：因为下方故意演示了 RunClientWithoutClose 泄漏 10 条未关闭的 TCP 连接，
	// 如果不强行清理客户端连接，ts.Close() 会卡住等待这些泄漏连接超时释放（约 5 秒）！
	// defer 是后进先出（LIFO），所以下面这行会在 ts.Close() 之前执行。
	defer ts.CloseClientConnections()

	const requests = 10

	noCloseStats, err := RunClientWithoutClose(context.Background(), ts.URL, requests)
	if err != nil {
		t.Fatalf("RunClientWithoutClose: %v", err)
	}
	noDrainStats, err := RunClientWithoutDrain(context.Background(), ts.URL, requests)
	if err != nil {
		t.Fatalf("RunClientWithoutDrain: %v", err)
	}
	goodStats, err := RunClientWithDrainAndReuse(context.Background(), ts.URL, requests)
	if err != nil {
		t.Fatalf("RunClientWithDrainAndReuse: %v", err)
	}

	t.Logf("[❌ 忘记 Close Body] 请求=%d, 新建 TCP 连接=%d, 复用连接=%d",
		noCloseStats.TotalRequests, noCloseStats.NewConns, noCloseStats.ReusedConns)
	t.Logf("[❌ 未排空大 Body]  请求=%d, 新建 TCP 连接=%d, 复用连接=%d",
		noDrainStats.TotalRequests, noDrainStats.NewConns, noDrainStats.ReusedConns)
	t.Logf("[✅ 排空并 Close]   请求=%d, 新建 TCP 连接=%d, 复用连接=%d",
		goodStats.TotalRequests, goodStats.NewConns, goodStats.ReusedConns)

	if noCloseStats.ReusedConns != 0 || noCloseStats.NewConns != requests {
		t.Fatalf("expected 0 reused conns when body is never closed, got %+v", noCloseStats)
	}
	if noDrainStats.ReusedConns != 0 || noDrainStats.NewConns != requests {
		t.Fatalf("expected 0 reused conns when >256KB body is not drained, got %+v", noDrainStats)
	}
	if goodStats.NewConns != 1 || goodStats.ReusedConns != requests-1 {
		t.Fatalf("expected 1 new conn and %d reused conns, got %+v", requests-1, goodStats)
	}
}
