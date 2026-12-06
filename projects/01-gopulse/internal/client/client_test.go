package client

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newConnCountingServer 启动一个带 TCP 新建连接计数器的本地测试服务器，
// 用于量化验证 Keep-Alive 连接池调优与 resp.Body 排空对底层 TCP 复用的决定性影响。
func newConnCountingServer(t testing.TB, bodySize int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	payload := []byte(strings.Repeat("A", bodySize))
	var newConns atomic.Int64

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &newConns
}

func TestClient_ConnectionReuseAndDrainBody(t *testing.T) {
	const (
		totalReqs = 20
		bodySize  = 16 * 1024 // 16KB 响应体：足以在未排空 Body 时破坏 Keep-Alive 复用
	)

	t.Run("tuned_keepalive_reuses_single_connection", func(t *testing.T) {
		srv, newConns := newConnCountingServer(t, bodySize)
		cfg := DefaultConfig(4)
		c := New(cfg)
		t.Cleanup(c.CloseIdleConnections)

		spec := RequestSpec{Method: http.MethodGet, URL: srv.URL}
		for range totalReqs {
			out := c.Do(context.Background(), spec)
			if out.Err != nil {
				t.Fatalf("unexpected error: %v", out.Err)
			}
			if out.StatusCode != http.StatusOK || out.BytesRead != bodySize {
				t.Fatalf("unexpected outcome: status=%d bytes=%d", out.StatusCode, out.BytesRead)
			}
		}

		if got := newConns.Load(); got != 1 {
			t.Fatalf("expected 1 reused TCP connection for %d sequential requests, got %d", totalReqs, got)
		}
	})

	t.Run("disable_keepalive_opens_new_conn_every_request", func(t *testing.T) {
		srv, newConns := newConnCountingServer(t, bodySize)
		cfg := DefaultConfig(4)
		cfg.DisableKeepAlives = true
		c := New(cfg)
		t.Cleanup(c.CloseIdleConnections)

		spec := RequestSpec{Method: http.MethodGet, URL: srv.URL}
		for range totalReqs {
			out := c.Do(context.Background(), spec)
			if out.Err != nil {
				t.Fatalf("unexpected error: %v", out.Err)
			}
		}

		if got := newConns.Load(); got != totalReqs {
			t.Fatalf("expected %d TCP connections when Keep-Alive is disabled, got %d", totalReqs, got)
		}
	})

	t.Run("no_drain_body_breaks_connection_reuse", func(t *testing.T) {
		// 使用 300KB 响应体：在 Go 1.23 中小响应体即会破坏复用；
		// 在更新版本 Go（如 1.25+/1.27）中标准库新增了最大 256KB 的后台异步补排空兜底（maxPostCloseReadBytes），
		// 超过 256KB 后仍会 100% 强制销毁底层 TCP 连接！用 300KB 可跨 Go 版本稳定复现此现象。
		const largeBodySize = 300 * 1024
		srv, newConns := newConnCountingServer(t, largeBodySize)
		cfg := DefaultConfig(4)
		cfg.DrainBody = false // 故意不排空 resp.Body，演示连接无法归还连接池
		c := New(cfg)
		t.Cleanup(c.CloseIdleConnections)

		spec := RequestSpec{Method: http.MethodGet, URL: srv.URL}
		for range totalReqs {
			out := c.Do(context.Background(), spec)
			if out.Err != nil {
				t.Fatalf("unexpected error: %v", out.Err)
			}
		}

		got := newConns.Load()
		t.Logf("no_drain_body (bodySize=%dB, reqs=%d) -> newConns=%d", largeBodySize, totalReqs, got)
		if got != totalReqs {
			t.Fatalf("expected %d new TCP connections when 300KB resp.Body is not drained, got %d", totalReqs, got)
		}
	})
}

func TestClient_ConcurrentPOSTAndTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			timer := time.NewTimer(200 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
				return
			}
			return
		}
		if r.Header.Get("X-Test-Token") != "gopulse-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	cfg := DefaultConfig(8)
	cfg.Timeout = 50 * time.Millisecond
	c := New(cfg)
	t.Cleanup(c.CloseIdleConnections)

	t.Run("concurrent_post_is_race_free", func(t *testing.T) {
		hdr := make(http.Header)
		hdr.Set("X-Test-Token", "gopulse-secret")
		spec := RequestSpec{
			Method:  http.MethodPost,
			URL:     srv.URL + "/ok",
			Headers: hdr,
			Body:    []byte(`{"hello":"gopulse"}`),
		}

		var wg sync.WaitGroup
		var errs atomic.Int64
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					out := c.Do(context.Background(), spec)
					if out.Err != nil || out.StatusCode != http.StatusCreated {
						errs.Add(1)
					}
				}
			}()
		}
		wg.Wait()

		if errs.Load() != 0 {
			t.Fatalf("expected 0 errors during concurrent POST, got %d", errs.Load())
		}
	})

	t.Run("request_timeout_triggers_deadline_exceeded", func(t *testing.T) {
		out := c.Do(context.Background(), RequestSpec{
			Method: http.MethodGet,
			URL:    srv.URL + "/slow",
		})
		if out.Err == nil {
			t.Fatal("expected timeout error, got nil")
		}
	})
}

var benchOutcomeSink Outcome

func runClientBenchmark(b *testing.B, cfg Config, bodySize int) {
	b.Helper()
	// 建议在 Windows 上使用 `-benchtime=300x` 运行，避免劣化基准瞬间打满 Windows 默认 16384 个临时端口。
	srv, newConns := newConnCountingServer(b, bodySize)
	c := New(cfg)
	b.Cleanup(c.CloseIdleConnections)

	spec := RequestSpec{Method: http.MethodGet, URL: srv.URL}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var local Outcome
		for pb.Next() {
			local = c.Do(context.Background(), spec)
			if local.Err != nil {
				b.Errorf("unexpected error: %v", local.Err)
				return
			}
		}
		benchOutcomeSink = local
	})
	b.StopTimer()
	b.ReportMetric(float64(newConns.Load()), "tcp_conns")
}

// BenchmarkClient_KeepAliveTuned 基准：开启 Keep-Alive + 连接池对齐并发度 + 完整排空 resp.Body（生产推荐）。
func BenchmarkClient_KeepAliveTuned(b *testing.B) {
	runClientBenchmark(b, DefaultConfig(64), 16*1024)
}

// BenchmarkClient_DefaultMaxIdle2 基准：模拟 Go 标准库默认 MaxIdleConnsPerHost=2 陷阱。
func BenchmarkClient_DefaultMaxIdle2(b *testing.B) {
	cfg := DefaultConfig(64)
	cfg.MaxIdleConnsPerHost = 2
	runClientBenchmark(b, cfg, 16*1024)
}

// BenchmarkClient_NoKeepAlive 基准：完全关闭 HTTP Keep-Alive（每次请求都新建 TCP 连接）。
func BenchmarkClient_NoKeepAlive(b *testing.B) {
	cfg := DefaultConfig(64)
	cfg.DisableKeepAlives = true
	runClientBenchmark(b, cfg, 16*1024)
}

// BenchmarkClient_DrainBody_300KB 基准：大响应体（300KB）下显式排空 Body，连接 100% 复用。
func BenchmarkClient_DrainBody_300KB(b *testing.B) {
	runClientBenchmark(b, DefaultConfig(64), 300*1024)
}

// BenchmarkClient_NoDrainBody_300KB 基准：大响应体（300KB > 256KB 标准库后台兜底阈值）下不排空 Body，连接池彻底失效。
func BenchmarkClient_NoDrainBody_300KB(b *testing.B) {
	cfg := DefaultConfig(64)
	cfg.DrainBody = false
	runClientBenchmark(b, cfg, 300*1024)
}
