package grpcinv

import (
	"context"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const RequestIDMetadataKey = "x-request-id"

type requestIDCtxKey struct{}

// ContextWithRequestID 把请求链路 ID 存入本地 Context，供客户端拦截器自动透传到 gRPC Metadata。
func ContextWithRequestID(ctx context.Context, reqID string) context.Context {
	return context.WithValue(ctx, requestIDCtxKey{}, reqID)
}

// RequestIDFromIncomingContext 从服务端收到的 gRPC HTTP/2 Header (Metadata) 中提取 x-request-id。
func RequestIDFromIncomingContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	vals := md.Get(RequestIDMetadataKey)
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

// UnaryClientRequestIDInterceptor 客户端拦截器（类比 Axios Request Interceptor）：
// 自动把 Context 中的 RequestID 写入 HTTP/2 Metadata，并记录客户端视角的调用耗时与状态码。
func UnaryClientRequestIDInterceptor(logger *slog.Logger) grpc.UnaryClientInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if reqID, ok := ctx.Value(requestIDCtxKey{}).(string); ok && reqID != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, RequestIDMetadataKey, reqID)
		}

		start := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)
		logger.Info("grpc client call",
			"method", method,
			"code", status.Code(err).String(),
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return err
	}
}

// UnaryServerLoggingAndRecoveryInterceptor 服务端拦截器（类比 Gin 中间件洋葱模型）：
// 1. 捕获 Handler 内部意外 panic 并转为标准 codes.Internal，绝不允许单次请求击穿整个 gRPC 进程；
// 2. 提取上游透传的 x-request-id 与 gRPC 自动换算的剩余 Deadline；
// 3. 记录结构化访问日志。
func UnaryServerLoggingAndRecoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	if logger == nil {
		logger = slog.Default()
	}
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (resp any, err error) {
		start := time.Now()
		reqID := RequestIDFromIncomingContext(ctx)

		var remainingMs int64 = -1
		if dl, hasDL := ctx.Deadline(); hasDL {
			remainingMs = time.Until(dl).Milliseconds()
		}

		defer func() {
			if r := recover(); r != nil {
				logger.Error("grpc server panic recovered",
					"method", info.FullMethod,
					"request_id", reqID,
					"panic", r,
				)
				err = status.Errorf(codes.Internal, "internal server error")
			}
			logger.Info("grpc server handled",
				"method", info.FullMethod,
				"request_id", reqID,
				"remaining_deadline_ms", remainingMs,
				"code", status.Code(err).String(),
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}()

		return handler(ctx, req)
	}
}
