package inventoryrpc

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"example.com/flashflow-v2/internal/telemetry"
)

// ServerTracingInterceptor 从 gRPC Incoming Metadata 提取 W3C traceparent，
// 让 inventory-rpc 服务成为同一条 Jaeger 分布式链路上的下游子节点！
func ServerTracingInterceptor() grpc.UnaryServerInterceptor {
	tracer := telemetry.Tracer("flashflow-inventory-rpc")
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx = telemetry.ExtractGRPCMetadata(ctx)
		ctx, span := tracer.Start(ctx, "grpc.server "+info.FullMethod,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("rpc.method", info.FullMethod)),
		)
		defer span.End()

		resp, err := handler(ctx, req)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, err.Error())
			span.SetAttributes(attribute.String("rpc.grpc.status_code", status.Code(err).String()))
		} else {
			span.SetAttributes(attribute.String("rpc.grpc.status_code", codes.OK.String()))
		}
		return resp, err
	}
}

// ServerRecoveryInterceptor 拦截服务端 Panic，防止单个异常请求打崩整个 gRPC 进程。
func ServerRecoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				logger.ErrorContext(ctx, "grpc server panic recovered",
					"method", info.FullMethod,
					"trace_id", telemetry.TraceIDFromContext(ctx),
					"panic", r,
					"stack", string(debug.Stack()),
				)
				err = status.Errorf(codes.Internal, "internal server error")
			}
		}()
		return handler(ctx, req)
	}
}

// ServerLoggingInterceptor 记录每笔 gRPC 请求耗时、状态码与 TraceID。
func ServerLoggingInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		dur := time.Since(start)
		code := status.Code(err)

		attrs := []any{
			"method", info.FullMethod,
			"code", code.String(),
			"duration_ms", dur.Milliseconds(),
			"trace_id", telemetry.TraceIDFromContext(ctx),
		}
		if err != nil {
			attrs = append(attrs, "err", err.Error())
			logger.WarnContext(ctx, "grpc request failed", attrs...)
		} else {
			logger.InfoContext(ctx, "grpc request completed", attrs...)
		}
		return resp, err
	}
}

// ClientTracingInterceptor 在发起 gRPC 调用前创建 Client Span 并将 W3C traceparent 写入 Outgoing Metadata。
func ClientTracingInterceptor() grpc.UnaryClientInterceptor {
	tracer := telemetry.Tracer("flashflow-order-consumer")
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, span := tracer.Start(ctx, "grpc.client "+method,
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(attribute.String("rpc.method", method)),
		)
		defer span.End()

		ctx = telemetry.InjectGRPCMetadata(ctx)
		err := invoker(ctx, method, req, reply, cc, opts...)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, err.Error())
			span.SetAttributes(attribute.String("rpc.grpc.status_code", status.Code(err).String()))
		} else {
			span.SetAttributes(attribute.String("rpc.grpc.status_code", codes.OK.String()))
		}
		return err
	}
}
