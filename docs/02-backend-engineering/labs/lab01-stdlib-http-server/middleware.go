package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// Middleware 是标准库洋葱中间件的核心类型签名：
// 接收一个“内层 http.Handler”，返回一个包装后的“外层 http.Handler”。
type Middleware func(http.Handler) http.Handler

// Chain 按阅读顺序（从外到内）串联多个中间件：
// Chain(final, M1, M2, M3) 的执行顺序为：
// 请求进来：M1(前) -> M2(前) -> M3(前) -> final -> M3(后) -> M2(后) -> M1(后)
func Chain(final http.Handler, middlewares ...Middleware) http.Handler {
	h := final
	// 倒序包裹：最后传入的中间件包在最内层，最先传入的包在最外层
	for i := len(middlewares) - 1; i >= 0; i-- {
		h = middlewares[i](h)
	}
	return h
}

// requestIDKey 使用未导出的空结构体作为 context.WithValue 的 Key，
// 防止不同包之间发生 Key 冲突（详见 Stage 1 08-context 文档）。
type requestIDKey struct{}

// RequestIDFromContext 从 Context 提取当前请求的追踪 ID。
func RequestIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey{}).(string); ok && id != "" {
		return id
	}
	return "unknown"
}

// RequestIDMiddleware 为每个请求生成或透传 X-Request-ID，并写入 Context 与响应头。
func RequestIDMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqID := r.Header.Get("X-Request-ID")
			if reqID == "" {
				reqID = generateRequestID()
			}
			// 同时写回响应头，方便前端/调用方在报错时把 X-Request-ID 报给后端查日志
			w.Header().Set("X-Request-ID", reqID)
			ctx := context.WithValue(r.Context(), requestIDKey{}, reqID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func generateRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return "req-" + hex.EncodeToString(b[:])
}

// statusRecorder 包装标准库 http.ResponseWriter，用于“偷看”内层 Handler 写出的状态码和字节数。
// 关键工程细节：实现 Unwrap() 方法，让 Go 1.20+ 的 http.NewResponseController(w) 能够穿透包装，
// 找到底层真实的 http.Flusher（Stage 4 SSE 流式转发的生命线！）和 http.Hijacker。
type statusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wroteHeader {
		return
	}
	sr.status = code
	sr.wroteHeader = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	if !sr.wroteHeader {
		sr.WriteHeader(http.StatusOK)
	}
	n, err := sr.ResponseWriter.Write(b)
	sr.bytes += n
	return n, err
}

// Flush 显式转发 http.Flusher（若底层支持），防止包装 ResponseWriter 意外破坏 SSE 流式刷新能力。
func (sr *statusRecorder) Flush() {
	if flusher, ok := sr.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap 供 Go 1.20+ http.ResponseController 反射穿透查找底层可选接口。
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// AccessLogMiddleware 记录每个请求的方法、路径、状态码、字节数与耗时（毫秒）。
func AccessLogMiddleware(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{
				ResponseWriter: w,
				status:         http.StatusOK,
			}

			// 洋葱模型核心：把控制权交给内层 Handler
			next.ServeHTTP(rec, r)

			// 内层执行完毕，沿着洋葱向外“剥壳”记录收尾日志
			logger.Info("http_request",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", rec.status),
				slog.Int("bytes", rec.bytes),
				slog.Float64("latency_ms", float64(time.Since(start).Microseconds())/1000.0),
				slog.String("remote_addr", r.RemoteAddr),
			)
		})
	}
}

// RecoveryMiddleware 捕获业务代码意外触发的 panic，避免单个请求导致整个 Go 服务进程崩溃退出。
// 注意：必须放在洋葱最外层（或紧贴 RequestID 之后），才能兜住所有内层中间件和 Handler 的 panic。
func RecoveryMiddleware(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Error("http_panic_recovered",
						slog.String("request_id", RequestIDFromContext(r.Context())),
						slog.String("method", r.Method),
						slog.String("path", r.URL.Path),
						slog.Any("panic", rec),
						slog.String("stack", string(debug.Stack())),
					)
					writeJSON(w, http.StatusInternalServerError, map[string]any{
						"error":      "internal server error",
						"request_id": RequestIDFromContext(r.Context()),
					})
				}
			}()

			next.ServeHTTP(w, r)
		})
	}
}

// RequestTimeoutMiddleware 为每个请求的 Context 注入硬性业务处理超时预算。
// 为什么不用 http.TimeoutHandler？
// http.TimeoutHandler 会在内部缓冲整个响应体，破坏流式响应（SSE）和部分自定义 ResponseWriter；
// 而基于 context.WithTimeout 向下游透传预算，配合业务层监听 <-r.Context().Done() 更符合 Go 现代工程惯例。
func RequestTimeoutMiddleware(timeout time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if timeout <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// writeJSON 是标准的 JSON 响应辅助函数，确保先设 Content-Type 再 WriteHeader。
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
