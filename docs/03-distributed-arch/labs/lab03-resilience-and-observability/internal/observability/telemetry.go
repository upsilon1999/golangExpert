package observability

import (
	"context"
	"fmt"
	"io"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// TelemetryConfig 控制 OpenTelemetry Trace 导出目标。
type TelemetryConfig struct {
	ServiceName  string
	OTLPEndpoint string    // 例如 "localhost:4317"（对应 infra/docker-compose.yml 的 gx-otel-collector）
	UseStdout    bool      // true 时离线打印 Span JSON，不依赖 Docker 即可直观学习
	StdoutWriter io.Writer // 可选，默认 os.Stdout
	SampleRatio  float64   // 采样率：本地学习默认 1.0（全量采样）；高并发生产通常用 ParentBased(TraceIDRatioBased(0.05))
}

// InitTracerProvider 初始化全局 OpenTelemetry TracerProvider 与 W3C TraceContext 传播器。
// 务必在程序优雅停机阶段调用返回的 shutdown(ctx)，把内存 Batch 缓冲里残留的 Span 刷完再退出！
func InitTracerProvider(ctx context.Context, cfg TelemetryConfig) (*sdktrace.TracerProvider, func(context.Context) error, error) {
	if cfg.ServiceName == "" {
		cfg.ServiceName = "lab03-obs-demo"
	}
	if cfg.OTLPEndpoint == "" {
		cfg.OTLPEndpoint = "localhost:4317"
	}
	if cfg.SampleRatio <= 0 || cfg.SampleRatio > 1 {
		cfg.SampleRatio = 1.0
	}

	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName(cfg.ServiceName),
			semconv.ServiceVersion("1.0.0"),
		),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("build otel resource: %w", err)
	}

	var exporter sdktrace.SpanExporter
	if cfg.UseStdout {
		opts := []stdouttrace.Option{stdouttrace.WithPrettyPrint()}
		if cfg.StdoutWriter != nil {
			opts = append(opts, stdouttrace.WithWriter(cfg.StdoutWriter))
		}
		exporter, err = stdouttrace.New(opts...)
	} else {
		// 本机 Docker OTel Collector 未启用 TLS，使用 WithInsecure 连接 localhost:4317
		exporter, err = otlptracegrpc.New(
			ctx,
			otlptracegrpc.WithEndpoint(cfg.OTLPEndpoint),
			otlptracegrpc.WithInsecure(),
		)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("create trace exporter: %w", err)
	}

	// 生产级采样器：如果上游已决定采样则跟随上游（ParentBased），否则按比例采样，确保同一条链路不会断成半截
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)

	// 注册全局 TracerProvider 与 W3C TraceContext（即 HTTP Header 里的 traceparent / tracestate）
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp, tp.Shutdown, nil
}
