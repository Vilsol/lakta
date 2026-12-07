package grpcclient

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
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
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	benchTarget  = "passthrough:///bufnet"
	benchBufSize = 1 << 20

	benchRequestID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
)

// defaultClientSlots are the slots a default client fills.
func defaultClientSlots() []lakta.ClientSlot {
	return []lakta.ClientSlot{lakta.ClientSlotTelemetry, lakta.ClientSlotRequestID, lakta.ClientSlotErrorMapping, lakta.ClientSlotDeadline}
}

type benchHealth struct {
	healthpb.UnimplementedHealthServer

	fail error
}

func (s benchHealth) Check(context.Context, *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

type dialer func(context.Context, string) (net.Conn, error)

// plainServer is a grpc-go server with no interceptors on an in-memory
// connection; its handler answers with fail.
func plainServer(tb testing.TB, fail error) dialer {
	tb.Helper()

	server := grpc.NewServer()
	healthpb.RegisterHealthServer(server, benchHealth{fail: fail})

	lis := bufconn.Listen(benchBufSize)
	go func() { _ = server.Serve(lis) }()
	tb.Cleanup(server.Stop)

	return func(context.Context, string) (net.Conn, error) { return lis.Dial() }
}

func plainClient(tb testing.TB, dial dialer) *grpc.ClientConn {
	tb.Helper()

	conn, err := grpc.NewClient(benchTarget, grpc.WithContextDialer(dial), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(tb, err)
	tb.Cleanup(func() { _ = conn.Close() })

	return conn
}

func laktaClient(tb testing.TB, dial dialer, options ...Option) *grpc.ClientConn {
	tb.Helper()

	return laktaClientIn(tb, lakta.NewContext(context.Background()), dial, options...)
}

// laktaClientIn is laktaClient on a DI context the caller has provided into.
func laktaClientIn(tb testing.TB, ctx context.Context, dial dialer, options ...Option) *grpc.ClientConn {
	tb.Helper()

	m := NewModule(append([]Option{
		func(c *Config) {
			c.Target = benchTarget
			c.Insecure = true
		},
		WithDialOptions(grpc.WithContextDialer(dial)),
	}, options...)...)
	testza.AssertNil(tb, lakta.InitModule(ctx, m))
	tb.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	return m.conn
}

// unsampledSDK provides the OpenTelemetry SDK the way the otel module does,
// sampling every call out: the default telemetry entry then records its
// metrics and sends the trace context, which is what telemetry costs a service
// for a call it does not trace.
func unsampledSDK(ctx context.Context) context.Context {
	lakta.ProvideValue[trace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
	lakta.ProvideValue[metric.MeterProvider](ctx, sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())))
	lakta.ProvideValue[propagation.TextMapPropagator](ctx, propagation.TraceContext{})

	return ctx
}

// servedRequest is the context of a call made while serving a request: it
// carries the request's ID, which the client forwards.
func servedRequest() context.Context {
	return lakta.WithRequestID(context.Background(), benchRequestID)
}

// benchCheck only asks whether the call failed: status.Code on a
// DownstreamError copies the status it wraps, which would be measured too.
func benchCheck(b *testing.B, ctx context.Context, conn *grpc.ClientConn, wantFailure bool) {
	b.Helper()

	client := healthpb.NewHealthClient(conn)
	req := &healthpb.HealthCheckRequest{Service: "bench"}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if _, err := client.Check(ctx, req); (err != nil) != wantFailure {
			b.Fatalf("got %v, want failure: %v", err, wantFailure)
		}
	}
}

// BenchmarkUnary is one unary call to a plain in-memory server: grpc-go's
// client alone, the module as it comes, and the module with one default slot
// emptied at a time.
func BenchmarkUnary(b *testing.B) {
	b.Run("bare", func(b *testing.B) {
		benchCheck(b, servedRequest(), plainClient(b, plainServer(b, nil)), false)
	})
	b.Run("defaults", func(b *testing.B) {
		benchCheck(b, servedRequest(), laktaClient(b, plainServer(b, nil)), false)
	})
	b.Run("defaults_no_request_id", func(b *testing.B) {
		benchCheck(b, context.Background(), laktaClient(b, plainServer(b, nil)), false)
	})
	b.Run("defaults_caller_deadline", func(b *testing.B) {
		ctx, cancel := context.WithTimeout(servedRequest(), time.Hour)
		defer cancel()

		benchCheck(b, ctx, laktaClient(b, plainServer(b, nil), func(c *Config) { c.MaxDeadline = 2 * time.Hour }), false)
	})
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) {
		benchCheck(b, servedRequest(), laktaClientIn(b, unsampledSDK(lakta.NewContext(context.Background())), plainServer(b, nil)), false)
	})

	for _, slot := range defaultClientSlots() {
		b.Run("without_"+slot.String(), func(b *testing.B) {
			benchCheck(b, servedRequest(), laktaClient(b, plainServer(b, nil), ReplaceSlot(slot)), false)
		})
	}
}

// BenchmarkUnaryNotFound is the failing call: the error mapping slot builds a
// DownstreamError from the status and its details.
func BenchmarkUnaryNotFound(b *testing.B) {
	fail := notFoundStatus(b)

	b.Run("bare", func(b *testing.B) {
		benchCheck(b, servedRequest(), plainClient(b, plainServer(b, fail)), true)
	})
	b.Run("defaults", func(b *testing.B) {
		benchCheck(b, servedRequest(), laktaClient(b, plainServer(b, fail)), true)
	})
	b.Run("without_error_mapping", func(b *testing.B) {
		benchCheck(b, servedRequest(), laktaClient(b, plainServer(b, fail), ReplaceSlot(lakta.ClientSlotErrorMapping)), true)
	})
}

// slotCall is one default slot entry called directly, with no connection
// behind it.
type slotCall struct {
	name string
	ctx  context.Context //nolint:containedctx // the context of the call
	run  func(ctx context.Context) error
}

const (
	callTelemetry       = "telemetry"
	callTelemetrySDK    = "telemetry_otel_sdk_unsampled"
	callRequestID       = "request_id"
	callRequestIDAbsent = "request_id_absent"
	callErrorMapping    = "error_mapping"
	callDeadline        = "deadline"
	callDeadlineOwn     = "deadline_caller_has_one"
)

// slotCalls returns the default interceptors as direct calls whose invoker
// returns fail.
func slotCalls(tb testing.TB, fail error) []slotCall {
	tb.Helper()

	invoker := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error { return fail }
	call := func(name string, ctx context.Context, interceptor grpc.UnaryClientInterceptor) slotCall {
		return slotCall{name: name, ctx: ctx, run: func(ctx context.Context) error {
			return interceptor(ctx, healthpb.Health_Check_FullMethodName, nil, nil, nil, invoker)
		}}
	}

	config := NewDefaultConfig()
	withDeadline, cancel := context.WithTimeout(servedRequest(), config.MaxDeadline/2)
	tb.Cleanup(cancel)

	// The telemetry entry on the no-op providers of a service without the
	// otel module, and on the SDK.
	telemetryOn := func(ctx context.Context) grpc.UnaryClientInterceptor {
		values, err := config.Slots.At(lakta.ClientSlotTelemetry)[0].Call(ctx, &config)
		testza.AssertNil(tb, err)

		return toInterceptors(values[0]).Unary
	}

	return []slotCall{
		call(callTelemetry, servedRequest(), telemetryOn(lakta.NewContext(context.Background()))),
		call(callTelemetrySDK, servedRequest(), telemetryOn(unsampledSDK(lakta.NewContext(context.Background())))),
		call(callRequestID, servedRequest(), requestIDUnaryInterceptor),
		call(callRequestIDAbsent, context.Background(), requestIDUnaryInterceptor),
		call(callErrorMapping, servedRequest(), errorMappingUnaryInterceptor),
		call(callDeadline, servedRequest(), deadlineInterceptor(&config)),
		call(callDeadlineOwn, withDeadline, deadlineInterceptor(&config)),
	}
}

// notFoundStatus is what a lakta server answers for apperrors.NotFound: the
// status with the ErrorInfo detail the error mapping reads. It is rendered
// here, under a logger that discards the boundary's failure line.
func notFoundStatus(tb testing.TB) error {
	tb.Helper()

	ctx := slox.Into(context.Background(), slog.New(slog.DiscardHandler))
	_, err := errgrpc.UnaryServerInterceptor()(ctx, nil, &grpc.UnaryServerInfo{},
		func(context.Context, any) (any, error) { return nil, apperrors.NotFound("no such thing") })
	testza.AssertEqual(tb, codes.NotFound, status.Code(err))

	return err
}

// BenchmarkSlot is each default interceptor on its own, without the
// connection whose noise hides it in BenchmarkUnary.
func BenchmarkSlot(b *testing.B) {
	for _, call := range slotCalls(b, nil) {
		b.Run(call.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := call.run(call.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	for _, call := range slotCalls(b, notFoundStatus(b)) {
		if call.name != callErrorMapping {
			continue
		}

		b.Run(call.name+"_not_found", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if apperrors.DownstreamCode(call.run(call.ctx)) != apperrors.CodeNotFound {
					b.Fatal("the call must fail as a downstream NOT_FOUND")
				}
			}
		})
	}
}
