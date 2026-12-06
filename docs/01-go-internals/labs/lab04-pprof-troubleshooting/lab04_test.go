package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

// =============================================================================
// 1. 表格驱动测试（Table-Driven Tests）+ t.Parallel()
// =============================================================================

func TestParseLogLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		input  string
		want   LogEntry
		wantOK bool
	}{
		{
			name:  "standard error log",
			input: "2026-12-06T13:00:01Z level=ERROR service=order user_id=u1024 latency_ms=235 msg=upstream_timeout",
			want: LogEntry{
				Timestamp: "2026-12-06T13:00:01Z",
				Level:     "ERROR",
				Service:   "order",
				UserID:    "u1024",
				LatencyMS: 235,
				Message:   "upstream_timeout",
			},
			wantOK: true,
		},
		{
			name:  "message containing spaces",
			input: "2026-12-06T13:00:02Z level=WARN service=gateway user_id=u2001 latency_ms=80 msg=slow upstream response",
			want: LogEntry{
				Timestamp: "2026-12-06T13:00:02Z",
				Level:     "WARN",
				Service:   "gateway",
				UserID:    "u2001",
				LatencyMS: 80,
				Message:   "slow upstream response",
			},
			wantOK: true,
		},
		{
			name:   "empty input",
			input:  "   ",
			wantOK: false,
		},
		{
			name:   "missing service field",
			input:  "2026-12-06T13:00:03Z level=INFO user_id=u1 latency_ms=10 msg=ok",
			wantOK: false,
		},
		{
			name:   "negative latency rejected",
			input:  "2026-12-06T13:00:04Z level=INFO service=auth user_id=u1 latency_ms=-5 msg=ok",
			wantOK: false,
		},
		{
			name:   "non-numeric latency rejected",
			input:  "2026-12-06T13:00:05Z level=INFO service=auth user_id=u1 latency_ms=abc msg=ok",
			wantOK: false,
		},
		{
			// 真实由 FuzzParseLogLine 发现并沉淀下来的边界回归用例！
			name:   "empty level value rejected (found by fuzzing)",
			input:  "0 service=0 level=",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ParseLogLine(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("ParseLogLine(%q) ok = %v, want %v", tc.input, ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Fatalf("ParseLogLine(%q) =\n  %+v\nwant:\n  %+v", tc.input, got, tc.want)
			}
		})
	}
}

// TestAnalyzeSlowAndFast_Equivalence 验证重构优化前后的业务逻辑输出 100% 一致。
// 性能调优铁律：永远先写等价性单测锁定正确性，再去优化速度！
func TestAnalyzeSlowAndFast_Equivalence(t *testing.T) {
	t.Parallel()

	logs := SampleLogs(200)
	slow := AnalyzeSlow(logs)
	fast := AnalyzeFast(logs)

	if !reflect.DeepEqual(slow, fast) {
		t.Fatalf("优化前后结果不一致！\nslow=%+v\nfast=%+v", slow, fast)
	}
	if fast.TotalLines != 200 {
		t.Fatalf("TotalLines = %d, want 200", fast.TotalLines)
	}
	if fast.ErrorCount == 0 {
		t.Fatal("预期样本中包含 ERROR 日志，但 ErrorCount = 0")
	}
}

// =============================================================================
// 2. httptest 测试：NewRecorder（单元测试）vs NewServer（端到端本地 HTTP）
// =============================================================================

func TestAppHandler_Recorder(t *testing.T) {
	t.Parallel()
	handler := NewAppHandler()

	t.Run("health check", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if body["status"] != "ok" {
			t.Fatalf("body[status] = %q, want ok", body["status"])
		}
	})

	t.Run("fast report endpoint", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/report/fast?lines=100", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var resp ReportResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal report: %v", err)
		}
		if resp.Mode != "fast_fixed" || resp.Report.TotalLines != 100 {
			t.Fatalf("unexpected report response: %+v", resp)
		}
	})
}

func TestAppHandler_NewServer(t *testing.T) {
	t.Parallel()

	// httptest.NewServer 会在本机随机空闲端口启动真实 HTTP Server，适合测完整 HTTP Client 链路
	ts := httptest.NewServer(NewAppHandler())
	t.Cleanup(ts.Close)

	resp, err := ts.Client().Get(ts.URL + "/api/v1/stats")
	if err != nil {
		t.Fatalf("GET /api/v1/stats failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var stats RuntimeStatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if stats.Goroutines <= 0 {
		t.Fatalf("goroutines = %d, want > 0", stats.Goroutines)
	}
}

// =============================================================================
// 3. Goroutine 泄漏复现开关 vs 零泄漏自动验收测试
// =============================================================================

// TestAuditLeak_Reproduce 默认跳过，防止污染正常测试；
// 学员设置环境变量 RUN_LEAK_DEMO=1 即可亲眼复现 Goroutine 泄漏检测失败。
func TestAuditLeak_Reproduce(t *testing.T) {
	if os.Getenv("RUN_LEAK_DEMO") != "1" {
		t.Skip("默认跳过泄漏复现测试；在 PowerShell 执行 $env:RUN_LEAK_DEMO=\"1\"; go test -v -run TestAuditLeak_Reproduce . 即可复现")
	}

	before := runtime.NumGoroutine()
	const calls = 30
	for i := 0; i < calls; i++ {
		_ = TriggerAuditLeak(10*time.Millisecond, 1*time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
	after := runtime.NumGoroutine()

	leaked := after - before
	if leaked > 0 {
		t.Fatalf("检测到严重 Goroutine 泄漏！调用前=%d，调用后=%d，永久卡死协程数=+%d", before, after, leaked)
	}
}

func TestAuditSafe_NoGoroutineLeak(t *testing.T) {
	// 注意：此测试测量全局 runtime.NumGoroutine()，刻意不加 t.Parallel()，避免与其他并发测试相互干扰
	runtime.GC()
	time.Sleep(10 * time.Millisecond)
	before := runtime.NumGoroutine()

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = TriggerAuditSafe(ctx, 15*time.Millisecond, 1*time.Millisecond)
		}()
	}
	wg.Wait()

	// 轮询等待调度器回收已退出的协程（最多 300ms）
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("期望协程数回落到 <= %d，但当前仍为 %d", before, runtime.NumGoroutine())
}

// =============================================================================
// 4. Benchmark 基准测试（包含防编译器死代码消除的 package-level sink）
// =============================================================================

var benchmarkReportSink Report

func BenchmarkAnalyzeSlow(b *testing.B) {
	logs := SampleLogs(300)
	b.ReportAllocs()
	b.ResetTimer() // 排除 SampleLogs 造数据的时间与内存分配，只测核心函数！

	var r Report
	for i := 0; i < b.N; i++ {
		r = AnalyzeSlow(logs)
	}
	benchmarkReportSink = r // 写入包级变量，防止编译器将“无人使用的返回值”整个优化删掉
}

func BenchmarkAnalyzeFast(b *testing.B) {
	logs := SampleLogs(300)
	b.ReportAllocs()
	b.ResetTimer()

	var r Report
	for i := 0; i < b.N; i++ {
		r = AnalyzeFast(logs)
	}
	benchmarkReportSink = r
}

var benchmarkEntrySink LogEntry

func BenchmarkParseLogLine(b *testing.B) {
	line := "2026-12-06T13:00:01Z level=ERROR service=order user_id=u1024 latency_ms=235 msg=upstream_timeout"
	b.ReportAllocs()
	b.ResetTimer()

	var e LogEntry
	for i := 0; i < b.N; i++ {
		e, _ = ParseLogLine(line)
	}
	benchmarkEntrySink = e
}

// =============================================================================
// 5. Fuzz 模糊测试（覆盖率引导随机变异，专治边界条件 panic）
// =============================================================================

func FuzzParseLogLine(f *testing.F) {
	// 添加种子语料（Seed Corpus）
	f.Add("2026-12-06T13:00:01Z level=ERROR service=order user_id=u1024 latency_ms=235 msg=timeout")
	f.Add("2026-12-06T13:00:02Z level=INFO service=auth user_id=u1 latency_ms=0 msg=ok with spaces")
	f.Add("")
	f.Add("invalid line without equals")
	f.Add("ts level=ERROR service=pay latency_ms=-999 msg=bad")

	f.Fuzz(func(t *testing.T, input string) {
		entry, ok := ParseLogLine(input)
		if !ok {
			return
		}
		// 不变量断言（Invariants）：只要解析成功，下面三条业务约束必须永远成立
		if entry.Level == "" {
			t.Fatalf("ParseLogLine(%q) returned ok=true with empty Level", input)
		}
		if entry.Service == "" {
			t.Fatalf("ParseLogLine(%q) returned ok=true with empty Service", input)
		}
		if entry.LatencyMS < 0 {
			t.Fatalf("ParseLogLine(%q) returned negative LatencyMS=%d", input, entry.LatencyMS)
		}
	})
}

// =============================================================================
// 6. go tool trace 采样专用并发任务测试
// =============================================================================

// TestTraceConcurrentPipeline 用于配合 `go test -run TestTraceConcurrentPipeline -trace=trace.out .`
// 生成包含多核并发调度、GC 标记与同步等待的 trace.out 文件。
func TestTraceConcurrentPipeline(t *testing.T) {
	logs := SampleLogs(300)
	const workers = 4

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(id int) {
			defer wg.Done()
			for round := 0; round < 3; round++ {
				if id%2 == 0 {
					_ = AnalyzeSlow(logs[:120]) // 制造高堆分配与 GC 活动，便于在 trace 中观察 GC 轨道
				} else {
					_ = AnalyzeFast(logs)
				}
			}
		}(i)
	}
	wg.Wait()
}
