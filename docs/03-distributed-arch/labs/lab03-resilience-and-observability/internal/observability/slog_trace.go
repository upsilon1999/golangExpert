package observability

import (
	"context"
	"io"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// TraceContextHandler 包装标准库 slog.Handler，自动从 ctx 中提取当前 OpenTelemetry Span 的
// trace_id 和 span_id 注入每一条结构化 JSON 日志，实现“从 Jaeger 火焰图一键反查对应日志，
// 或从报错日志一键跳回 Jaeger 整条链路”的 Logs ↔ Traces 闭环！
type TraceContextHandler struct {
	next slog.Handler
}

// NewTraceLogger 创建自带 trace_id / span_id 自动关联的 JSON 结构化日志器。
func NewTraceLogger(w io.Writer, level slog.Level) *slog.Logger {
	base := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: level,
	})
	return slog.New(&TraceContextHandler{next: base})
}

func (h *TraceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *TraceContextHandler) Handle(ctx context.Context, r slog.Record) error {
	spanCtx := trace.SpanContextFromContext(ctx)
	if spanCtx.IsValid() {
		// 克隆一份 Record 避免修改调用方复用的记录结构（slog.Handler 规范要求）
		clone := r.Clone()
		clone.AddAttrs(
			slog.String("trace_id", spanCtx.TraceID().String()),
			slog.String("span_id", spanCtx.SpanID().String()),
		)
		return h.next.Handle(ctx, clone)
	}
	return h.next.Handle(ctx, r)
}

func (h *TraceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &TraceContextHandler{next: h.next.WithAttrs(attrs)}
}

func (h *TraceContextHandler) WithGroup(name string) slog.Handler {
	return &TraceContextHandler{next: h.next.WithGroup(name)}
}
