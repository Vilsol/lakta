package grpcserver_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	publicInstance = "public"
	transport      = "grpc"
	codeInternal   = "INTERNAL"

	checkSpan = "grpc.health.v1.Health/Check"
	watchSpan = "grpc.health.v1.Health/Watch"

	callerTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerSpanID  = "00f067aa0ba902b7"
)

// telemetryProbe collects what a server emits. Its providers reach the
// module through DI, the way the otel module's do.
type telemetryProbe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func (p *telemetryProbe) module() *testkit.MockModule {
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader))

	m := testkit.NewMockModule()
	m.OnInit = func(ctx context.Context) error {
		lakta.ProvideValue[oteltrace.TracerProvider](ctx, tracer)
		lakta.ProvideValue[metric.MeterProvider](ctx, meter)
		lakta.ProvideValue[propagation.TextMapPropagator](ctx, propagation.TraceContext{})

		return nil
	}

	return m
}

// measurement is one series of the duration histogram.
type measurement struct {
	attrs map[string]string
	count uint64
}

func (p *telemetryProbe) collect(t *testing.T) []metricdata.Metrics {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

	var metrics []metricdata.Metrics
	for _, scope := range collected.ScopeMetrics {
		metrics = append(metrics, scope.Metrics...)
	}

	return metrics
}

func (p *telemetryProbe) durations(t *testing.T) []measurement {
	t.Helper()

	var measurements []measurement
	for _, m := range p.collect(t) {
		data, ok := m.Data.(metricdata.Histogram[float64])
		if m.Name != telemetry.MetricServerDuration || !ok {
			continue
		}

		for _, dp := range data.DataPoints {
			attrs := map[string]string{}
			for _, kv := range dp.Attributes.ToSlice() {
				attrs[string(kv.Key)] = kv.Value.AsString()
			}
			measurements = append(measurements, measurement{attrs: attrs, count: dp.Count})
		}
	}

	return measurements
}

func (p *telemetryProbe) active(t *testing.T) int64 {
	t.Helper()

	var total int64
	for _, m := range p.collect(t) {
		if data, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == telemetry.MetricServerActive {
			for _, dp := range data.DataPoints {
				total += dp.Value
			}
		}
	}

	return total
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

// recordedErrors returns the messages of the errors recorded on a span.
func recordedErrors(span sdktrace.ReadOnlySpan) []string {
	var messages []string
	for _, event := range span.Events() {
		for _, kv := range event.Attributes {
			if event.Name == "exception" && kv.Key == "exception.message" {
				messages = append(messages, kv.Value.AsString())
			}
		}
	}

	return messages
}

// startMeasured starts a server whose telemetry the probe collects.
func startMeasured(t *testing.T, options ...grpcserver.Option) (*grpc.ClientConn, *telemetryProbe) {
	t.Helper()

	probe := &telemetryProbe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	m := grpcserver.NewModule(append([]grpcserver.Option{local, grpcserver.WithName(publicInstance)}, options...)...)
	testkit.NewRuntimeHarness(t, probe.module(), m)

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, m).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn, probe
}

func serving(service healthpb.HealthServer) grpcserver.Option {
	return grpcserver.WithService(&healthpb.Health_ServiceDesc, service)
}

// The health service here is one the application registered: it is measured
// like any other service.
func TestTelemetry_MeasuresACallUnderItsProcedureAndCode(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		answer error
		wire   codes.Code
		code   string
		span   otelcodes.Code
		// recorded is the error the span holds, which the caller is not told.
		recorded []string
	}{
		"a success": {nil, codes.OK, telemetry.CodeOK, otelcodes.Unset, nil},
		// A caller's mistake is an answer, not a failure of the service.
		"a caller's mistake": {apperrors.NotFound("no such order"), codes.NotFound, "NOT_FOUND", otelcodes.Unset, nil},
		"a fault of the service": {
			apperrors.Internal("ledger corrupt").WithCause(errForeign), codes.Internal, codeInternal, otelcodes.Error, []string{errForeign.Error()},
		},
		"a foreign error": {errForeign, codes.Internal, codeInternal, otelcodes.Error, []string{errForeign.Error()}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, probe := startMeasured(t, serving(funcHealthServer{err: tt.answer}))

			header, st := checkHeader(t.Context(), t, healthpb.NewHealthClient(conn))
			testza.AssertEqual(t, tt.wire, st.Code())
			if tt.wire == codes.Internal {
				testza.AssertEqual(t, "internal error", st.Message())
			}

			testza.AssertEqual(t, []measurement{{
				attrs: map[string]string{
					telemetry.AttrTransport: transport, telemetry.AttrInstance: publicInstance,
					telemetry.AttrProcedure: checkProcedure, telemetry.AttrCode: tt.code,
				},
				count: 1,
			}}, probe.durations(t))
			testza.AssertEqual(t, int64(0), probe.active(t))

			spans := probe.spans.Ended()
			testza.AssertLen(t, spans, 1)
			testza.AssertEqual(t, checkSpan, spans[0].Name())
			testza.AssertEqual(t, oteltrace.SpanKindServer, spans[0].SpanKind())
			testza.AssertEqual(t, tt.span, spans[0].Status().Code)
			testza.AssertEqual(t, tt.recorded, recordedErrors(spans[0]))
			testza.AssertEqual(t, map[string]string{
				telemetry.AttrTransport: transport, telemetry.AttrInstance: publicInstance,
				telemetry.AttrProcedure: checkProcedure, telemetry.AttrCode: tt.code,
				"rpc.system": transport, "rpc.service": "grpc.health.v1.Health", "rpc.method": "Check",
				"rpc.grpc.status_code":   strconv.Itoa(int(tt.wire)),
				lakta.RequestIDAttribute: header.Get(grpcserver.RequestIDMetadataKey)[0],
			}, spanAttrs(spans[0]))
		})
	}
}

func TestTelemetry_ContinuesTheCallersTrace(t *testing.T) {
	t.Parallel()

	conn, probe := startMeasured(t, serving(funcHealthServer{}))

	ctx := metadata.AppendToOutgoingContext(t.Context(), "traceparent", "00-"+callerTraceID+"-"+callerSpanID+"-01")
	_, st := checkHeader(ctx, t, healthpb.NewHealthClient(conn))
	testza.AssertEqual(t, codes.OK, st.Code())

	spans := probe.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, callerTraceID, spans[0].SpanContext().TraceID().String())
	testza.AssertEqual(t, callerSpanID, spans[0].Parent().SpanID().String())
	testza.AssertTrue(t, spans[0].Parent().IsRemote())
}

// spanServer reports the span its handlers run in.
type spanServer struct {
	healthpb.UnimplementedHealthServer

	seen chan oteltrace.SpanContext
}

func (s *spanServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	s.seen <- oteltrace.SpanContextFromContext(stream.Context())
	return stream.Send(&healthpb.HealthCheckResponse{}) //nolint:wrapcheck // test double
}

func TestTelemetry_MeasuresAStreamOnceForAsLongAsItRuns(t *testing.T) {
	t.Parallel()

	service := &spanServer{seen: make(chan oteltrace.SpanContext, 1)}
	conn, probe := startMeasured(t, serving(service))

	stream, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, err = stream.Recv()
	testza.AssertNil(t, err)
	_, err = stream.Recv()
	testza.AssertTrue(t, errors.Is(err, io.EOF))

	testza.AssertEqual(t, []measurement{{
		attrs: map[string]string{
			telemetry.AttrTransport: transport, telemetry.AttrInstance: publicInstance,
			telemetry.AttrProcedure: watchProcedure, telemetry.AttrCode: telemetry.CodeOK,
		},
		count: 1,
	}}, probe.durations(t))
	testza.AssertEqual(t, int64(0), probe.active(t))

	spans := probe.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, watchSpan, spans[0].Name())
	testza.AssertEqual(t, "Watch", spanAttrs(spans[0])["rpc.method"])
	// The handler runs inside the span: what it calls continues the trace.
	testza.AssertEqual(t, spans[0].SpanContext().SpanID(), (<-service.seen).SpanID())
}

func TestTelemetry_LeavesOutTheModulesOwnHealthService(t *testing.T) {
	t.Parallel()

	conn, probe := startMeasured(t, func(c *grpcserver.Config) { c.HealthCheck = true })

	testza.AssertEqual(t, codes.OK, check(t, healthpb.NewHealthClient(conn)).Code())
	testza.AssertEqual(t, codes.Unimplemented, watch(t, healthpb.NewHealthClient(conn)).Code())

	testza.AssertLen(t, probe.spans.Ended(), 0)
	testza.AssertLen(t, probe.durations(t), 0)
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	conn, probe := startMeasured(t, serving(funcHealthServer{}), grpcserver.ReplaceSlot(grpcserver.SlotTelemetry))

	testza.AssertEqual(t, codes.OK, check(t, healthpb.NewHealthClient(conn)).Code())

	testza.AssertLen(t, probe.spans.Ended(), 0)
	testza.AssertLen(t, probe.collect(t), 0)
}

// With no boundary to report the answer, the status that goes on the wire is
// what is measured.
func TestTelemetry_WithoutABoundaryMeasuresTheStatusSent(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		answer error
		code   string
		span   otelcodes.Code
	}{
		"a status":        {status.Error(codes.NotFound, "no such order"), "NOT_FOUND", otelcodes.Unset},
		"a foreign error": {errForeign, codeInternal, otelcodes.Error},
		"a deadline":      {context.DeadlineExceeded, "DEADLINE_EXCEEDED", otelcodes.Error},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, probe := startMeasured(t, serving(funcHealthServer{err: tt.answer}), grpcserver.ReplaceSlot(grpcserver.SlotErrorBoundary))
			check(t, healthpb.NewHealthClient(conn))

			spans := probe.spans.Ended()
			testza.AssertLen(t, spans, 1)
			testza.AssertEqual(t, tt.code, spanAttrs(spans[0])[telemetry.AttrCode])
			testza.AssertEqual(t, tt.span, spans[0].Status().Code)
			testza.AssertEqual(t, tt.code, probe.durations(t)[0].attrs[telemetry.AttrCode])
		})
	}
}

// grpc.UnknownServiceHandler hands the stream interceptors whatever method
// name a caller makes up.
func TestTelemetry_MethodsNoServiceDeclaresShareOneProcedure(t *testing.T) {
	t.Parallel()

	conn, probe := startMeasured(t, serving(funcHealthServer{}),
		grpcserver.WithServerOptions(grpc.UnknownServiceHandler(func(any, grpc.ServerStream) error { return nil })))

	for _, method := range []string{"/made.Up/One", "/made.Up/Two"} {
		stream, err := conn.NewStream(t.Context(), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, method)
		testza.AssertNil(t, err)
		testza.AssertTrue(t, errors.Is(stream.RecvMsg(&healthpb.HealthCheckResponse{}), io.EOF))
	}

	measurements := probe.durations(t)
	testza.AssertLen(t, measurements, 1)
	testza.AssertEqual(t, uint64(2), measurements[0].count)
	testza.AssertEqual(t, "(unknown)", measurements[0].attrs[telemetry.AttrProcedure])

	spans := probe.spans.Ended()
	testza.AssertLen(t, spans, 2)
	testza.AssertEqual(t, "(unknown)", spans[0].Name())
	_, named := spanAttrs(spans[0])["rpc.method"]
	testza.AssertFalse(t, named)
}

// The module answers a panic that got past an emptied recovery slot, outside
// the telemetry slot.
func TestTelemetry_EndsACallWhoseHandlerPanickedPastTheRecoverySlot(t *testing.T) {
	t.Parallel()

	conn, probe := startMeasured(t, serving(panicHealthServer{}), grpcserver.ReplaceSlot(grpcserver.SlotRecovery))

	testza.AssertEqual(t, codes.Internal, check(t, healthpb.NewHealthClient(conn)).Code())

	testza.AssertEqual(t, int64(0), probe.active(t))
	spans := probe.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, codeInternal, spanAttrs(spans[0])[telemetry.AttrCode])
	testza.AssertEqual(t, otelcodes.Error, spans[0].Status().Code)
}
