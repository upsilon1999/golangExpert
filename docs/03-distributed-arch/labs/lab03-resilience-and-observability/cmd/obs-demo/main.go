package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/golangExpert/lab03-resilience-and-observability/internal/observability"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP 业务与 /metrics 监听地址（默认 :8080 对齐 infra/prometheus/prometheus.yml）")
	pprofAddr := flag.String("pprof-addr", "127.0.0.1:6060", "独立的本地 pprof 剖析端口（严禁暴露在公网业务端口！）")
	otlpEndpoint := flag.String("otlp", "localhost:4317", "OTel Collector OTLP gRPC 上报地址")
	useStdout := flag.Bool("stdout", false, "离线模式：直接向终端打印 Trace JSON，无需启动 Docker Jaeger")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := observability.NewTraceLogger(os.Stdout, slog.LevelInfo)

	// 1. 初始化 OpenTelemetry TracerProvider（含 W3C TraceContext 传播器）
	tp, shutdownTrace, err := observability.InitTracerProvider(ctx, observability.TelemetryConfig{
		ServiceName:  "lab03-obs-demo",
		OTLPEndpoint: *otlpEndpoint,
		UseStdout:    *useStdout,
		SampleRatio:  1.0,
	})
	if err != nil {
		logger.Error("init tracer provider failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTrace(flushCtx); err != nil {
			logger.Error("flush tracer provider failed", slog.String("error", err.Error()))
		}
	}()

	// 2. 启动独立隔离的 pprof 诊断端口（严格仅绑定 127.0.0.1，严禁 import _ "net/http/pprof" 污染业务路由）
	pprofMux := http.NewServeMux()
	pprofMux.HandleFunc("/debug/pprof/", pprof.Index)
	pprofMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	pprofMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	pprofMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	pprofMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	pprofSrv := &http.Server{
		Addr:              *pprofAddr,
		Handler:           pprofMux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("pprof server stopped", slog.String("error", err.Error()))
		}
	}()

	// 3. 启动主 HTTP 业务与 Prometheus /metrics 服务（带四大超时 + 优雅停机）
	metrics := observability.NewHTTPMetrics()
	demo := observability.NewDemoServer(tp.Tracer("lab03-obs-demo"), logger, metrics)
	apiSrv := &http.Server{
		Addr:              *addr,
		Handler:           demo.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		logger.Info("obs-demo server started",
			slog.String("addr", *addr),
			slog.String("pprof_addr", *pprofAddr),
			slog.String("otlp_endpoint", *otlpEndpoint),
			slog.Bool("stdout_mode", *useStdout),
		)
		baseURL := "http://localhost" + *addr
		if len(*addr) > 0 && (*addr)[0] != ':' {
			baseURL = "http://" + *addr
		}
		fmt.Fprintln(os.Stderr, ">> 试试触发不同故障模式：")
		fmt.Fprintf(os.Stderr, "   curl.exe \"%s/api/checkout?mode=normal\"\n", baseURL)
		fmt.Fprintf(os.Stderr, "   curl.exe \"%s/api/checkout?mode=slow-db\"\n", baseURL)
		fmt.Fprintf(os.Stderr, "   curl.exe \"%s/api/checkout?mode=slow-cpu\"\n", baseURL)
		fmt.Fprintf(os.Stderr, "   curl.exe \"%s/api/checkout?mode=lock-wait\"\n", baseURL)
		fmt.Fprintf(os.Stderr, "   curl.exe \"%s/api/checkout?mode=error\"\n", baseURL)
		if err := apiSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api server failed", slog.String("error", err.Error()))
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutdown signal received, draining in-flight requests...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = apiSrv.Shutdown(shutdownCtx)
	_ = pprofSrv.Shutdown(shutdownCtx)
}
