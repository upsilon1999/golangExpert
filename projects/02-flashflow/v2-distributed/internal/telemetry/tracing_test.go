package telemetry

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"
)

func TestTraceParentAndGRPCMetadataPropagation(t *testing.T) {
	shutdown, err := InitTracer(context.Background(), "test-svc", "", false, nil)
	if err != nil {
		t.Fatalf("InitTracer failed: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	ctx, rootSpan := Tracer("test").Start(context.Background(), "root-op")
	defer rootSpan.End()

	rootTraceID := TraceIDFromContext(ctx)
	if rootTraceID == "" {
		t.Fatal("expected non-empty root trace id")
	}

	// 1. Outbox / Kafka W3C traceparent 透传验证
	tp := InjectTraceParent(ctx)
	if tp == "" {
		t.Fatal("expected non-empty traceparent")
	}
	extracted := ExtractTraceParent(context.Background(), tp)
	if got := TraceIDFromContext(extracted); got != rootTraceID {
		t.Fatalf("trace id mismatch after Outbox/Kafka propagation: want %s, got %s", rootTraceID, got)
	}

	// 2. gRPC Metadata 透传验证
	outCtx := InjectGRPCMetadata(extracted)
	outMD, ok := metadata.FromOutgoingContext(outCtx)
	if !ok {
		t.Fatal("expected outgoing grpc metadata")
	}
	inCtx := metadata.NewIncomingContext(context.Background(), outMD)
	serverCtx := ExtractGRPCMetadata(inCtx)
	if got := TraceIDFromContext(serverCtx); got != rootTraceID {
		t.Fatalf("trace id mismatch after gRPC metadata propagation: want %s, got %s", rootTraceID, got)
	}
}
