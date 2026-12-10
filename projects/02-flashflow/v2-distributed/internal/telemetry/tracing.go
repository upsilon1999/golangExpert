package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

// InitTracer 初始化 OpenTelemetry TracerProvider，通过 OTLP gRPC 上报到本机 otel-collector (:4317) -> Jaeger (:16686)。
// 当 enabled=false 时仅注册 W3C TraceContext 透传器，避免单元测试中产生无意义网络重试。
func InitTracer(ctx context.Context, serviceName, otlpEndpoint string, enabled bool, logger *slog.Logger) (func(context.Context) error, error) {
	if logger == nil {
		logger = slog.Default()
	}

	// 全局注册 W3C TraceContext + Baggage 传播器：保证 HTTP / Outbox / Kafka / gRPC 四层 traceparent 格式完全统一
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	if !enabled || strings.TrimSpace(otlpEndpoint) == "" {
		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		otel.SetTracerProvider(tp)
		return tp.Shutdown, nil
	}

	expCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	exporter, err := otlptracegrpc.New(expCtx,
		otlptracegrpc.WithEndpoint(otlpEndpoint),
		otlptracegrpc.WithInsecure(),
	)
	if err != nil {
		return nil, fmt.Errorf("create otlp grpc trace exporter (%s): %w", otlpEndpoint, err)
	}

	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName(serviceName),
			semconv.ServiceVersion("v2.0.0"),
			semconv.DeploymentEnvironment("local"),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("build otel resource: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(500*time.Millisecond)),
		sdktrace.WithResource(res),
		// 本地学习与压测 100% 采样，确保每一笔秒杀都能在 Jaeger 完整查到火焰图
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	otel.SetTracerProvider(tp)
	logger.Info("opentelemetry tracer initialized", "service", serviceName, "otlp_endpoint", otlpEndpoint)
	return tp.Shutdown, nil
}

// Tracer 返回带统一命名前缀的 Tracer 实例。
func Tracer(name string) trace.Tracer {
	return otel.Tracer(name)
}

// TraceIDFromContext 提取当前 Span 的 32 位十六进制 TraceID，便于写入 slog 结构化日志和 HTTP 响应头。
func TraceIDFromContext(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}

// InjectTraceParent 将当前 Context 序列化为标准 W3C traceparent 字符串（例如 00-<trace_id>-<span_id>-01），
// 写入 PostgreSQL outbox_events.trace_parent 列，让异步 Relay 进程无缝接续同一条 Jaeger 链路！
func InjectTraceParent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	return carrier.Get("traceparent")
}

// ExtractTraceParent 将 W3C traceparent 字符串还原为带父 SpanContext 的 Context。
func ExtractTraceParent(ctx context.Context, traceParent string) context.Context {
	if strings.TrimSpace(traceParent) == "" {
		return ctx
	}
	carrier := propagation.MapCarrier{"traceparent": strings.TrimSpace(traceParent)}
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

// grpcMetadataCarrier 将 gRPC metadata.MD 适配为 OTel TextMapCarrier，实现跨 gRPC 服务的 Trace 透传。
type grpcMetadataCarrier struct {
	md metadata.MD
}

func (c grpcMetadataCarrier) Get(key string) string {
	vals := c.md.Get(strings.ToLower(key))
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (c grpcMetadataCarrier) Set(key, value string) {
	c.md.Set(strings.ToLower(key), value)
}

func (c grpcMetadataCarrier) Keys() []string {
	keys := make([]string, 0, len(c.md))
	for k := range c.md {
		keys = append(keys, k)
	}
	return keys
}

// InjectGRPCMetadata 将当前 Span 上下文注入 gRPC Outgoing Metadata。
func InjectGRPCMetadata(ctx context.Context) context.Context {
	md, ok := metadata.FromOutgoingContext(ctx)
	if ok {
		md = md.Copy()
	} else {
		md = metadata.New(nil)
	}
	otel.GetTextMapPropagator().Inject(ctx, grpcMetadataCarrier{md: md})
	return metadata.NewOutgoingContext(ctx, md)
}

// ExtractGRPCMetadata 从 gRPC Incoming Metadata 提取父 Span 上下文。
func ExtractGRPCMetadata(ctx context.Context) context.Context {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, grpcMetadataCarrier{md: md.Copy()})
}
