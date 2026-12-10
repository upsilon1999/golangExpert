package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// InitTracer 初始化 OpenTelemetry TracerProvider。
// 若未开启 EnableOTel（或本地未启动 Jaeger/OTel Collector），返回无害 No-op shutdown 函数，
// 保证只启动 `--profile core`（PostgreSQL + Redis）时主服务依然零报错丝滑启动。
func InitTracer(ctx context.Context, serviceName, otlpEndpoint string, enabled bool, log *slog.Logger) func(context.Context) error {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	if !enabled || otlpEndpoint == "" {
		return func(context.Context) error { return nil }
	}

	exp, err := otlptracegrpc.New(ctx,
		otlptracegrpc.WithEndpoint(otlpEndpoint),
		otlptracegrpc.WithInsecure(),
	)
	if err != nil {
		if log != nil {
			log.Warn("failed to initialize OTLP trace exporter, falling back to no-op tracer", "endpoint", otlpEndpoint, "err", err)
		}
		return func(context.Context) error { return nil }
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(serviceName)),
	)
	if err != nil {
		res = resource.Default()
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	if log != nil {
		log.Info("OpenTelemetry tracer initialized", "service", serviceName, "endpoint", otlpEndpoint)
	}
	return tp.Shutdown
}
