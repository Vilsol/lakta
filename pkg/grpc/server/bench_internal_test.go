package grpcserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	benchUnaryMethod  = "/bench.v1.Bench/Check"
	benchStreamMethod = "/bench.v1.Bench/Watch"

	benchBufSize = 1 << 20

	benchInboundID   = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	benchTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00"
	benchCallee      = "bench"
)

// defaultServerSlots are the slots a default server fills.
func defaultServerSlots() []Slot {
	return []Slot{SlotTelemetry, SlotRequestID, SlotAccessLog, SlotErrorBoundary, SlotRecovery, SlotDeadline, SlotValidate}
}

// formattingLogger writes every record as JSON to nowhere. A service logs its
// access line for every request, so formatting it is part of what a request
// costs; discardLogger is the same pipeline with the level off.
func formattingLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // slog.DiscardHandler would skip the formatting being measured
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// unsampledSDK provides the OpenTelemetry SDK the way the otel module does,
// sampling every call out: the default telemetry entry then records its
// metrics and propagates the trace, which is what telemetry costs a service
// for a call it does not trace.
func unsampledSDK(ctx context.Context) context.Context {
	lakta.ProvideValue[trace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
	lakta.ProvideValue[metric.MeterProvider](ctx, sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())))
	lakta.ProvideValue[propagation.TextMapPropagator](ctx, propagation.TraceContext{})

	return ctx
}

// benchDesc is an application service over the health messages, written the
// way protoc-gen-go-grpc writes one. It is not the health service itself,
// which the pipeline treats specially. fail is what the unary handler returns.
func benchDesc(fail error) *grpc.ServiceDesc {
	check := func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(healthpb.HealthCheckRequest)
		if err := dec(in); err != nil {
			return nil, err
		}

		handler := func(context.Context, any) (any, error) {
			if fail != nil {
				return nil, fail
			}
			return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
		}
		if interceptor == nil {
			return handler(ctx, in)
		}

		return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: benchUnaryMethod}, handler)
	}

	watch := func(_ any, stream grpc.ServerStream) error {
		in := new(healthpb.HealthCheckRequest)
		if err := stream.RecvMsg(in); err != nil {
			return err //nolint:wrapcheck // test double
		}

		return stream.SendMsg(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING})
	}

	return &grpc.ServiceDesc{
		ServiceName: "bench.v1.Bench",
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Check", Handler: check}},
		Streams:     []grpc.StreamDesc{{StreamName: "Watch", Handler: watch, ServerStreams: true}},
	}
}

func benchServerStreamDesc() *grpc.StreamDesc {
	return &grpc.StreamDesc{StreamName: "Watch", ServerStreams: true}
}

// serveInMemory serves server on an in-memory connection and returns a plain
// client connection to it.
func serveInMemory(tb testing.TB, server *grpc.Server) *grpc.ClientConn {
	tb.Helper()

	lis := bufconn.Listen(benchBufSize)
	go func() { _ = server.Serve(lis) }()
	tb.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	testza.AssertNil(tb, err)
	tb.Cleanup(func() { _ = conn.Close() })

	return conn
}

func bareServer(tb testing.TB, fail error) *grpc.ClientConn {
	tb.Helper()

	server := grpc.NewServer()
	server.RegisterService(benchDesc(fail), struct{}{})

	return serveInMemory(tb, server)
}

// benchModule initializes a server module the way the runtime does, with
// logger as the runtime's logger.
func benchModule(tb testing.TB, logger *slog.Logger, fail error, options ...Option) *Module {
	tb.Helper()

	return benchModuleIn(tb, lakta.NewContext(context.Background()), logger, fail, options...)
}

// benchModuleIn is benchModule on a DI context the caller has provided into.
func benchModuleIn(tb testing.TB, ctx context.Context, logger *slog.Logger, fail error, options ...Option) *Module {
	tb.Helper()

	ctx = slox.Into(ctx, logger)
	m := NewModule(append([]Option{WithService(benchDesc(fail), struct{}{})}, options...)...)
	injectRuntimeCtx(m, ctx)
	testza.AssertNil(tb, lakta.InitModule(ctx, m))

	return m
}

func laktaServer(tb testing.TB, logger *slog.Logger, fail error, options ...Option) *grpc.ClientConn {
	tb.Helper()

	return serveInMemory(tb, benchModule(tb, logger, fail, options...).server)
}

func unsampledServer(tb testing.TB, logger *slog.Logger) *grpc.ClientConn {
	tb.Helper()

	return serveInMemory(tb, benchModuleIn(tb, unsampledSDK(lakta.NewContext(context.Background())), logger, nil).server)
}

func benchUnary(b *testing.B, conn *grpc.ClientConn, want codes.Code) {
	b.Helper()

	ctx := context.Background()
	req := &healthpb.HealthCheckRequest{Service: benchCallee}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		resp := new(healthpb.HealthCheckResponse)
		if err := conn.Invoke(ctx, benchUnaryMethod, req, resp); status.Code(err) != want {
			b.Fatalf("got %v, want %v", err, want)
		}
	}
}

func benchStream(b *testing.B, conn *grpc.ClientConn) {
	b.Helper()

	ctx := context.Background()
	desc := benchServerStreamDesc()
	req := &healthpb.HealthCheckRequest{Service: benchCallee}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		stream, err := conn.NewStream(ctx, desc, benchStreamMethod)
		if err != nil {
			b.Fatal(err)
		}
		if err := stream.SendMsg(req); err != nil {
			b.Fatal(err)
		}
		if err := stream.CloseSend(); err != nil {
			b.Fatal(err)
		}

		resp := new(healthpb.HealthCheckResponse)
		if err := stream.RecvMsg(resp); err != nil {
			b.Fatal(err)
		}
		if err := stream.RecvMsg(resp); err != io.EOF { //nolint:errorlint // grpc-go returns io.EOF itself
			b.Fatalf("got %v, want io.EOF", err)
		}
	}
}

// BenchmarkUnary is one unary call over an in-memory connection, client
// included: grpc-go alone, the module as it comes, and the module with one
// default slot emptied at a time.
func BenchmarkUnary(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchUnary(b, bareServer(b, nil), codes.OK) })
	b.Run("defaults", func(b *testing.B) { benchUnary(b, laktaServer(b, formattingLogger(), nil), codes.OK) })
	b.Run("defaults_log_off", func(b *testing.B) { benchUnary(b, laktaServer(b, discardLogger(), nil), codes.OK) })
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) { benchUnary(b, unsampledServer(b, formattingLogger()), codes.OK) })
	b.Run("defaults_health_check", func(b *testing.B) {
		benchUnary(b, laktaServer(b, formattingLogger(), nil, func(c *Config) { c.HealthCheck = true }), codes.OK)
	})
	b.Run("defaults_default_deadline", func(b *testing.B) {
		benchUnary(b, laktaServer(b, formattingLogger(), nil, func(c *Config) { c.DefaultDeadline = time.Minute }), codes.OK)
	})

	for _, slot := range defaultServerSlots() {
		b.Run("without_"+slot.String(), func(b *testing.B) {
			benchUnary(b, laktaServer(b, formattingLogger(), nil, ReplaceSlot(slot)), codes.OK)
		})
	}
}

// BenchmarkUnaryNotFound is the failing call: the error is rendered with its
// details and logged by the boundary, then logged again by the access log.
func BenchmarkUnaryNotFound(b *testing.B) {
	b.Run("bare", func(b *testing.B) {
		benchUnary(b, bareServer(b, status.Error(codes.NotFound, "no such thing")), codes.NotFound)
	})
	b.Run("defaults", func(b *testing.B) {
		benchUnary(b, laktaServer(b, formattingLogger(), apperrors.NotFound("no such thing")), codes.NotFound)
	})
	b.Run("defaults_log_off", func(b *testing.B) {
		benchUnary(b, laktaServer(b, discardLogger(), apperrors.NotFound("no such thing")), codes.NotFound)
	})
}

// BenchmarkServerStream is one server-streaming call of one message.
func BenchmarkServerStream(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchStream(b, bareServer(b, nil)) })
	b.Run("defaults", func(b *testing.B) { benchStream(b, laktaServer(b, formattingLogger(), nil)) })
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) { benchStream(b, unsampledServer(b, formattingLogger())) })
}

// headerSink stands in for the transport stream grpc.SetHeader writes to.
type headerSink struct{}

func (headerSink) Method() string               { return benchUnaryMethod }
func (headerSink) SetHeader(metadata.MD) error  { return nil }
func (headerSink) SendHeader(metadata.MD) error { return nil }
func (headerSink) SetTrailer(metadata.MD) error { return nil }

// slotCall is one default slot entry called directly, with no transport and
// nothing else around it.
type slotCall struct {
	name string
	ctx  context.Context //nolint:containedctx // the request context of the call
	run  func(ctx context.Context) error
}

const (
	callContextJoin      = "context_join"
	callRequestIDInbound = "request_id_inbound"
	callTelemetrySDK     = "telemetry_otel_sdk_unsampled"
	callTelemetryTraced  = "telemetry_traced_caller"
)

// slotCalls returns each interceptor-shaped piece of the unary pipeline as a
// direct call whose handler returns fail: the context join every call starts
// with, then the default slots.
func slotCalls(tb testing.TB, logger *slog.Logger, fail error) []slotCall {
	tb.Helper()

	m := benchModule(tb, logger, fail)

	request := grpc.NewContextWithServerTransportStream(context.Background(), headerSink{})
	joined, release := lakta.JoinContext(m.serveContext(), request)
	tb.Cleanup(release)

	req := &healthpb.HealthCheckRequest{Service: benchCallee}
	resp := &healthpb.HealthCheckResponse{}
	info := &grpc.UnaryServerInfo{FullMethod: benchUnaryMethod}
	handler := func(context.Context, any) (any, error) { return resp, fail }

	calls := make([]slotCall, 0, len(defaultServerSlots())+4)
	add := func(name string, ctx context.Context, interceptor grpc.UnaryServerInterceptor) {
		calls = append(calls, slotCall{name: name, ctx: ctx, run: func(ctx context.Context) error {
			_, err := interceptor(ctx, req, info, handler)
			return err
		}})
	}

	add(callContextJoin, request, func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, release := lakta.JoinContext(m.serveContext(), ctx)
		defer release()

		return handler(ctx, req)
	})

	for _, slot := range defaultServerSlots() {
		values, err := m.config.Slots.At(slot)[0].Call(joined, &m.config)
		testza.AssertNil(tb, err)
		add(slot.String(), joined, toInterceptors(values[0]).Unary)
	}

	inbound := metadata.NewIncomingContext(joined, metadata.Pairs(RequestIDMetadataKey, benchInboundID))
	add(callRequestIDInbound, inbound, requestIDInterceptors().Unary)

	// The telemetry entry again, on the SDK: the default above runs on the
	// no-op providers of a service without the otel module.
	values, err := m.config.Slots.At(SlotTelemetry)[0].Call(unsampledSDK(lakta.NewContext(context.Background())), &m.config)
	testza.AssertNil(tb, err)
	add(callTelemetrySDK, joined, toInterceptors(values[0]).Unary)
	add(callTelemetryTraced, metadata.NewIncomingContext(joined, metadata.Pairs("traceparent", benchTraceparent)), toInterceptors(values[0]).Unary)

	return calls
}

// BenchmarkSlot is each default slot entry on its own, without the transport
// whose noise hides it in BenchmarkUnary.
func BenchmarkSlot(b *testing.B) {
	for _, call := range slotCalls(b, formattingLogger(), nil) {
		b.Run(call.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := call.run(call.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	// The access log sits outside the boundary and sees the rendered status;
	// the boundary sees what the handler returned.
	failures := map[string]error{
		SlotAccessLog.String():     status.Error(codes.NotFound, "no such thing"),
		SlotErrorBoundary.String(): apperrors.NotFound("no such thing"),
	}
	for name, fail := range failures {
		for _, call := range slotCalls(b, formattingLogger(), fail) {
			if call.name != name {
				continue
			}

			b.Run(call.name+"_not_found", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := call.run(call.ctx); err == nil {
						b.Fatal("the call must fail")
					}
				}
			})
		}
	}
}
