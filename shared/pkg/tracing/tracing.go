package tracing

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var enabled atomic.Bool

func Enabled() bool {
	return enabled.Load()
}

func Init(ctx context.Context, service string) (func(context.Context) error, error) {
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		enabled.Store(false)
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(endpoint, "/")+"/v1/traces"))
	if err != nil {
		return nil, err
	}
	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName(service)))
	if err != nil {
		return nil, err
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(
			exporter,
			sdktrace.WithMaxQueueSize(32768),
			sdktrace.WithMaxExportBatchSize(4096),
			sdktrace.WithBatchTimeout(10*time.Second),
		),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	enabled.Store(true)
	return func(ctx context.Context) error {
		enabled.Store(false)
		return provider.Shutdown(ctx)
	}, nil
}

func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}

type incomingCarrier struct{ metadata.MD }

func (c incomingCarrier) Get(key string) string {
	v := c.MD.Get(key)
	if len(v) > 0 {
		return v[0]
	}
	return ""
}
func (c incomingCarrier) Set(key, value string) { c.MD.Set(key, value) }
func (c incomingCarrier) Keys() []string {
	keys := make([]string, 0, len(c.MD))
	for k := range c.MD {
		keys = append(keys, k)
	}
	return keys
}

func UnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if !Enabled() {
			return handler(ctx, req)
		}
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			ctx = otel.GetTextMapPropagator().Extract(ctx, incomingCarrier{md})
		}
		ctx, span := otel.Tracer("goflow/grpc").Start(ctx, info.FullMethod,
			trace.WithAttributes(
				attribute.String("rpc.system", "grpc"),
				attribute.String("rpc.method", info.FullMethod),
			),
		)
		defer span.End()
		resp, err := handler(ctx, req)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, status.Code(err).String())
		}
		return resp, err
	}
}

func UnaryClientInterceptor() grpc.UnaryClientInterceptor {
	return UnaryClientInterceptorWithTimeout(3 * time.Second)
}

func UnaryClientInterceptorWithTimeout(timeout time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, endSpan := startClientSpan(ctx, method, cc)
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		err := invoker(ctx, method, req, reply, cc, opts...)
		if shouldRetryGRPC(ctx, method, err) {
			err = retryGRPCOnce(ctx, method, req, reply, cc, invoker, opts...)
		}
		endSpan(err)
		return err
	}
}

func startClientSpan(ctx context.Context, method string, cc *grpc.ClientConn) (context.Context, func(error)) {
	if !Enabled() {
		return ctx, func(error) {}
	}
	ctx, span := otel.Tracer("goflow/grpc").Start(ctx, method)
	if cc != nil {
		span.SetAttributes(attribute.String("server.address", cc.Target()))
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	otel.GetTextMapPropagator().Inject(ctx, incomingCarrier{md})
	ctx = metadata.NewOutgoingContext(ctx, md)
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, status.Code(err).String())
		}
		span.End()
	}
}

func shouldRetryGRPC(ctx context.Context, method string, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	name := method[strings.LastIndex(method, "/")+1:]
	isRead := strings.HasPrefix(name, "Get") || strings.HasPrefix(name, "List") || name == "IsTokenValid"
	code := status.Code(err)
	return isRead && (code == grpccodes.Unavailable || code == grpccodes.DeadlineExceeded)
}

func retryGRPCOnce(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return invoker(ctx, method, req, reply, cc, opts...)
	case <-ctx.Done():
		return ctx.Err()
	}
}
