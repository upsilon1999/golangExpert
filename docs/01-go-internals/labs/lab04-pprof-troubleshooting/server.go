package main

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"time"
)

// ReportResponse 是 HTTP 报表接口的 JSON 响应结构。
type ReportResponse struct {
	Mode        string `json:"mode"`
	DurationMS  int64  `json:"duration_ms"`
	AuditStatus string `json:"audit_status"`
	Goroutines  int    `json:"goroutines"`
	Report      Report `json:"report"`
}

// RuntimeStatsResponse 用于实时观察内存、GC 次数与 Goroutine 数量变化。
type RuntimeStatsResponse struct {
	Goroutines   int    `json:"goroutines"`
	HeapAllocKB  uint64 `json:"heap_alloc_kb"`
	TotalAllocKB uint64 `json:"total_alloc_kb"`
	NumGC        uint32 `json:"num_gc"`
}

// NewAppHandler 构建业务路由（注意：刻意不挂载 /debug/pprof 到业务端口，遵循生产安全隔离原则）。
func NewAppHandler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// 故意埋雷的慢接口：CPU 热点（循环编译正则）+ 高频堆分配（+= / Sprintf）+ Goroutine 泄漏
	mux.HandleFunc("GET /api/v1/report/slow", func(w http.ResponseWriter, r *http.Request) {
		n := parseLinesParam(r, 300)
		logs := SampleLogs(n)

		start := time.Now()
		report := AnalyzeSlow(logs)
		// 故意触发 1 次审计超时泄漏（子协程需 15ms，超时 1ms，无缓冲通道永久卡死）
		auditStatus := TriggerAuditLeak(15*time.Millisecond, 1*time.Millisecond)
		elapsed := time.Since(start)

		writeJSON(w, http.StatusOK, ReportResponse{
			Mode:        "slow_buggy",
			DurationMS:  elapsed.Milliseconds(),
			AuditStatus: auditStatus,
			Goroutines:  runtime.NumGoroutine(),
			Report:      report,
		})
	})

	// 优化修复后的快接口：零正则解析 + strings.Builder 预分配 + Context 零泄漏
	mux.HandleFunc("GET /api/v1/report/fast", func(w http.ResponseWriter, r *http.Request) {
		n := parseLinesParam(r, 300)
		logs := SampleLogs(n)

		start := time.Now()
		report := AnalyzeFast(logs)
		auditStatus := TriggerAuditSafe(r.Context(), 15*time.Millisecond, 1*time.Millisecond)
		elapsed := time.Since(start)

		writeJSON(w, http.StatusOK, ReportResponse{
			Mode:        "fast_fixed",
			DurationMS:  elapsed.Milliseconds(),
			AuditStatus: auditStatus,
			Goroutines:  runtime.NumGoroutine(),
			Report:      report,
		})
	})

	mux.HandleFunc("GET /api/v1/stats", func(w http.ResponseWriter, r *http.Request) {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		writeJSON(w, http.StatusOK, RuntimeStatsResponse{
			Goroutines:   runtime.NumGoroutine(),
			HeapAllocKB:  m.HeapAlloc / 1024,
			TotalAllocKB: m.TotalAlloc / 1024,
			NumGC:        m.NumGC,
		})
	})

	return mux
}

func parseLinesParam(r *http.Request, defaultN int) int {
	raw := r.URL.Query().Get("lines")
	if raw == "" {
		return defaultN
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > 5000 {
		return defaultN
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
