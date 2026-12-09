package tracing

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestInitDisabledAndEnabled(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	shutdown, err := Init(context.Background(), "test-svc")
	if err != nil {
		t.Fatalf("Init disabled failed: %v", err)
	}
	if Enabled() {
		t.Fatal("expected tracing to be disabled when OTEL_EXPORTER_OTLP_ENDPOINT is empty")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown disabled failed: %v", err)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	shutdown, err = Init(context.Background(), "test-svc")
	if err != nil {
		t.Fatalf("Init enabled failed: %v", err)
	}
	if !Enabled() {
		t.Fatal("expected tracing to be enabled when OTEL_EXPORTER_OTLP_ENDPOINT is set")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown enabled failed: %v", err)
	}
	if Enabled() {
		t.Fatal("expected tracing to be disabled after shutdown")
	}
}

func TestInterceptorsWhenDisabled(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	shutdown, err := Init(context.Background(), "test-svc")
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	srv := UnaryServerInterceptor()
	resp, err := srv(context.Background(), "req", &grpc.UnaryServerInfo{FullMethod: "/svc/Method"}, func(ctx context.Context, req any) (any, error) {
		if TraceID(ctx) != "" {
			t.Fatal("expected empty trace_id when tracing is disabled")
		}
		return "ok", nil
	})
	if err != nil || resp != "ok" {
		t.Fatalf("unexpected server interceptor result: resp=%v err=%v", resp, err)
	}

	cli := UnaryClientInterceptorWithTimeout(time.Second)
	calls := 0
	err = cli(context.Background(), "/svc/GetBalance", nil, nil, nil, func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		calls++
		if _, ok := metadata.FromOutgoingContext(ctx); ok {
			t.Fatal("expected no injected outgoing metadata when tracing is disabled")
		}
		if calls == 1 {
			return status.Error(grpccodes.Unavailable, "temp")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected client interceptor error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 1 retry for GetBalance, got %d calls", calls)
	}
}
