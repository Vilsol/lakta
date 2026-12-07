package grpcclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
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
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	billingInstance = "billing"

	checkProcedure = "/grpc.health.v1.Health/Check"
	watchProcedure = "/grpc.health.v1.Health/Watch"
	checkSpan      = "grpc.health.v1.Health/Check"

	transport    = "grpc"
	codeNotFound = "NOT_FOUND"
	codeInternal = "INTERNAL"
	traceparent  = "traceparent"
)

// telemetryProbe collects what clients and servers emit. Its providers reach
// the modules through DI, the way the otel module's do.
type telemetryProbe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader

	tracer trace.TracerProvider
	meter  metric.MeterProvider
}

func newTelemetryProbe() *telemetryProbe {
	p := &telemetryProbe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.meter = sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader))

	return p
}

func (p *telemetryProbe) provide(ctx context.Context) {
	lakta.ProvideValue(ctx, p.tracer)
	lakta.ProvideValue(ctx, p.meter)
	lakta.ProvideValue[propagation.TextMapPropagator](ctx, propagation.TraceContext{})
}

// client returns a health client of a module instance named billingInstance
// whose telemetry the probe collects.
//
//nolint:ireturn // grpc client is inherently an interface
func (p *telemetryProbe) client(t *testing.T, addr string, options ...grpcclient.Option) healthpb.HealthClient {
	t.Helper()

	h := testkit.NewHarness(t)
	p.provide(h.Ctx())

	return healthClientIn(t, h, addr, append([]grpcclient.Option{grpcclient.WithName(billingInstance)}, options...)...)
}

// measurement is one series of a duration histogram.
type measurement struct {
	attrs map[string]string
	count uint64
}

func (p *telemetryProbe) durations(t *testing.T, name string) []measurement {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

	var measurements []measurement
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			data, ok := m.Data.(metricdata.Histogram[float64])
			if m.Name != name || !ok {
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
	}

	return measurements
}

// ended waits for n spans to end: a stream the caller walked away from is
// ended from another goroutine.
func (p *telemetryProbe) ended(t *testing.T, n int) []sdktrace.ReadOnlySpan {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for len(p.spans.Ended()) < n && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, n)

	return spans
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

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

// rejecting stands in for a circuit breaker: it answers in the client's stead.
func rejecting(context.Context, string, any, any, *grpc.ClientConn, grpc.UnaryInvoker, ...grpc.CallOption) error {
	return apperrors.Unavailable("billing is failing, not calling it")
}

func TestTelemetry_MeasuresACallUnderItsProcedureAndCode(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		answer  func(ctx context.Context) error
		timeout time.Duration
		options []grpcclient.Option

		code   string
		wire   string
		failed bool
	}{
		"a success":                 {answer: func(context.Context) error { return nil }, code: telemetry.CodeOK, wire: "0"},
		"the callee's answer":       {answer: answering(t, codes.NotFound, noteMissing), code: codeNotFound, wire: "5", failed: true},
		"the caller's own deadline": {answer: untilCallerGone, timeout: 50 * time.Millisecond, code: "DEADLINE_EXCEEDED", wire: "4", failed: true},
		"a rejection by the client's own pipeline": {
			options: []grpcclient.Option{grpcclient.WithSlot(lakta.ClientSlotResilience, rejecting)},
			code:    "UNAVAILABLE", wire: "14", failed: true,
		},
		"the callee's status with the error mapping slot emptied": {
			answer:  answering(t, codes.NotFound, noteMissing),
			options: []grpcclient.Option{grpcclient.ReplaceSlot(lakta.ClientSlotErrorMapping)},
			code:    codeNotFound, wire: "5", failed: true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			addr := startCallee(t, tt.answer)
			host, port, err := net.SplitHostPort(addr)
			testza.AssertNil(t, err)

			probe := newTelemetryProbe()
			client := probe.client(t, addr, tt.options...)

			ctx := t.Context()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}

			_, err = client.Check(ctx, &healthpb.HealthCheckRequest{})
			testza.AssertEqual(t, tt.failed, err != nil)

			testza.AssertEqual(t, []measurement{{
				attrs: map[string]string{
					telemetry.AttrTransport: transport, telemetry.AttrInstance: billingInstance,
					telemetry.AttrProcedure: checkProcedure, telemetry.AttrCode: tt.code,
				},
				count: 1,
			}}, probe.durations(t, telemetry.MetricClientDuration))

			spans := probe.ended(t, 1)
			testza.AssertEqual(t, checkSpan, spans[0].Name())
			testza.AssertEqual(t, trace.SpanKindClient, spans[0].SpanKind())
			testza.AssertEqual(t, map[string]string{
				telemetry.AttrTransport: transport, telemetry.AttrInstance: billingInstance,
				telemetry.AttrProcedure: checkProcedure, telemetry.AttrCode: tt.code,
				"rpc.system": transport, "rpc.service": "grpc.health.v1.Health", "rpc.method": "Check", "rpc.grpc.status_code": tt.wire,
				// The target as configured, not the address it resolved to.
				"server.address": host, "server.port": port,
			}, spanAttrs(spans[0]))

			// To a client every call that did not succeed has failed.
			if tt.failed {
				testza.AssertEqual(t, otelcodes.Error, spans[0].Status().Code)
				testza.AssertLen(t, recordedErrors(spans[0]), 1)
			} else {
				testza.AssertEqual(t, otelcodes.Unset, spans[0].Status().Code)
			}
		})
	}
}

func TestTelemetry_SendsTheTraceContextNextToTheCallersMetadata(t *testing.T) {
	t.Parallel()

	addr, service := startMetadataServer(t)
	probe := newTelemetryProbe()
	client := probe.client(t, addr)

	// A gateway forwarding its inbound metadata sends on the trace context it
	// received: the callee must get this call's instead, and only that.
	ctx := metadata.AppendToOutgoingContext(t.Context(), traceparent, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "x-tenant", "acme")

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	span := probe.ended(t, 1)[0].SpanContext()
	seen := <-service.seen
	testza.AssertEqual(t, []string{"00-" + span.TraceID().String() + "-" + span.SpanID().String() + "-01"}, seen.Get(traceparent))
	testza.AssertEqual(t, []string{"acme"}, seen.Get("x-tenant"))

	stream, err := client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	drain(t, stream, err)

	span = probe.ended(t, 2)[1].SpanContext()
	testza.AssertEqual(t, []string{"00-" + span.TraceID().String() + "-" + span.SpanID().String() + "-01"}, (<-service.seen).Get(traceparent))
}

// laktaServer starts a lakta gRPC server answering Check with answer, its
// telemetry collected by the probe.
func (p *telemetryProbe) laktaServer(t *testing.T, answer error) string {
	t.Helper()

	providers := testkit.NewMockModule()
	providers.OnInit = func(ctx context.Context) error {
		p.provide(ctx)
		return nil
	}

	server := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, &calleeServer{answer: func(context.Context) error { return answer }}),
	)
	testkit.NewRuntimeHarness(t, providers, server)

	return testkit.WaitForAddr(t, server).String()
}

func TestTelemetry_ClientAndServerShareOneTrace(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		answer error
		code   string
		// The answer decides whether the server's span failed; the client's
		// fails for any call that did not succeed.
		server   otelcodes.Code
		client   otelcodes.Code
		recorded []string
	}{
		"a success":          {nil, telemetry.CodeOK, otelcodes.Unset, otelcodes.Unset, nil},
		"a caller's mistake": {apperrors.NotFound(noteMissing), codeNotFound, otelcodes.Unset, otelcodes.Error, nil},
		"a fault of the service": {
			apperrors.Internal("ledger corrupt").WithCause(errors.New("pq: connection refused")), codeInternal,
			otelcodes.Error, otelcodes.Error,
			// The cause, which the status sent to the client does not carry.
			[]string{"pq: connection refused"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			probe := newTelemetryProbe()
			client := probe.client(t, probe.laktaServer(t, tt.answer))

			_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
			if tt.code == codeInternal {
				// What the server recorded on its span is not what it told the caller.
				testza.AssertEqual(t, "internal error", asDownstream(t, err).Message)
			}

			// The server's span ends first: it is the inner one.
			spans := probe.ended(t, 2)
			served, called := spans[0], spans[1]
			testza.AssertEqual(t, trace.SpanKindServer, served.SpanKind())
			testza.AssertEqual(t, trace.SpanKindClient, called.SpanKind())

			testza.AssertEqual(t, called.SpanContext().TraceID(), served.SpanContext().TraceID())
			testza.AssertEqual(t, called.SpanContext().SpanID(), served.Parent().SpanID())

			testza.AssertEqual(t, tt.server, served.Status().Code)
			testza.AssertEqual(t, tt.recorded, recordedErrors(served))
			testza.AssertEqual(t, tt.client, called.Status().Code)

			for _, name := range []string{telemetry.MetricServerDuration, telemetry.MetricClientDuration} {
				measurements := probe.durations(t, name)
				testza.AssertLen(t, measurements, 1)
				testza.AssertEqual(t, tt.code, measurements[0].attrs[telemetry.AttrCode])
				testza.AssertEqual(t, checkProcedure, measurements[0].attrs[telemetry.AttrProcedure])
			}
		})
	}
}

func TestTelemetry_MeasuresAServerStreamOnceWhenItEnds(t *testing.T) {
	t.Parallel()

	probe := newTelemetryProbe()
	client := probe.client(t, startCallee(t, func(context.Context) error { return nil }))

	ctx, cancel := context.WithCancel(t.Context())
	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	// Open until the caller has read it to its end.
	testza.AssertLen(t, probe.spans.Ended(), 0)

	_, err = stream.Recv()
	testza.AssertTrue(t, errors.Is(err, io.EOF))
	// Cancelling afterwards, as callers do on their way out, ends nothing twice.
	cancel()
	_, _ = stream.Recv()

	spans := probe.ended(t, 1)
	testza.AssertEqual(t, otelcodes.Unset, spans[0].Status().Code)
	testza.AssertEqual(t, []measurement{{
		attrs: map[string]string{
			telemetry.AttrTransport: transport, telemetry.AttrInstance: billingInstance,
			telemetry.AttrProcedure: watchProcedure, telemetry.AttrCode: telemetry.CodeOK,
		},
		count: 1,
	}}, probe.durations(t, telemetry.MetricClientDuration))
}

func TestTelemetry_AStreamThatFailsEndsWithTheCalleesAnswer(t *testing.T) {
	t.Parallel()

	probe := newTelemetryProbe()
	client := probe.client(t, startCallee(t, answering(t, codes.FailedPrecondition, "room closed")))

	stream, err := client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, err = stream.Recv()
	testza.AssertEqual(t, apperrors.CodeFailedPrecondition, apperrors.DownstreamCode(err))

	spans := probe.ended(t, 1)
	testza.AssertEqual(t, otelcodes.Error, spans[0].Status().Code)
	testza.AssertEqual(t, "FAILED_PRECONDITION", spanAttrs(spans[0])[telemetry.AttrCode])
}

// Cancelling the context is one of the ways grpc-go offers to be done with a
// stream; a caller who does that never reads it to its end.
func TestTelemetry_AStreamTheCallerWalksAwayFromEndsAsCancelled(t *testing.T) {
	t.Parallel()

	probe := newTelemetryProbe()
	client := probe.client(t, startCallee(t, untilCallerGone))

	ctx, cancel := context.WithCancel(t.Context())
	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	cancel()

	spans := probe.ended(t, 1)
	testza.AssertEqual(t, "CANCELED", spanAttrs(spans[0])[telemetry.AttrCode])
	testza.AssertEqual(t, "1", spanAttrs(spans[0])["rpc.grpc.status_code"])

	// Reading the stream afterwards finds it over and ends nothing again.
	_, err = stream.Recv()
	testza.AssertTrue(t, errors.Is(err, context.Canceled))
	testza.AssertLen(t, probe.spans.Ended(), 1)
	testza.AssertEqual(t, uint64(1), probe.durations(t, telemetry.MetricClientDuration)[0].count)
}

// A call that streams only its requests is over with its one response.
func TestTelemetry_AClientStreamEndsWithItsResponse(t *testing.T) {
	t.Parallel()

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	testza.AssertNil(t, err)

	srv := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		return stream.SendMsg(&healthpb.HealthCheckResponse{})
	}))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	probe := newTelemetryProbe()
	h := testkit.NewHarness(t)
	probe.provide(h.Ctx())

	m := grpcclient.NewModule(
		insecureTarget(lis.Addr().String()),
		grpcclient.WithClient(func(cc grpc.ClientConnInterface) grpc.ClientConnInterface { return cc }),
	)
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	stream, err := lakta.MustInvoke[grpc.ClientConnInterface](h.Ctx()).NewStream(t.Context(), &grpc.StreamDesc{ClientStreams: true}, "/test.Upload/Put")
	testza.AssertNil(t, err)
	testza.AssertNil(t, stream.SendMsg(&healthpb.HealthCheckRequest{}))
	testza.AssertNil(t, stream.CloseSend())
	testza.AssertLen(t, probe.spans.Ended(), 0)

	testza.AssertNil(t, stream.RecvMsg(&healthpb.HealthCheckResponse{}))

	spans := probe.ended(t, 1)
	testza.AssertEqual(t, "test.Upload/Put", spans[0].Name())
	testza.AssertEqual(t, telemetry.CodeOK, spanAttrs(spans[0])[telemetry.AttrCode])
}

// The telemetry slot is the outermost: it sees the call, not its attempts.
func TestTelemetry_ARetriedCallIsOneMeasurement(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	addr := startCallee(t, func(context.Context) error {
		if attempts.Add(1) == 1 {
			return status.Error(codes.Unavailable, "starting up")
		}
		return nil
	})

	retrying := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if err := invoker(ctx, method, req, reply, cc, opts...); status.Code(err) != codes.Unavailable {
			return err
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	probe := newTelemetryProbe()
	client := probe.client(t, addr, grpcclient.WithSlot(lakta.ClientSlotResilience, retrying))

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int32(2), attempts.Load())

	testza.AssertLen(t, probe.ended(t, 1), 1)
	testza.AssertEqual(t, []measurement{{
		attrs: map[string]string{
			telemetry.AttrTransport: transport, telemetry.AttrInstance: billingInstance,
			telemetry.AttrProcedure: checkProcedure, telemetry.AttrCode: telemetry.CodeOK,
		},
		count: 1,
	}}, probe.durations(t, telemetry.MetricClientDuration))
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	addr, service := startMetadataServer(t)
	probe := newTelemetryProbe()
	client := probe.client(t, addr, grpcclient.ReplaceSlot(lakta.ClientSlotTelemetry))

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	testza.AssertLen(t, (<-service.seen).Get(traceparent), 0)
	testza.AssertLen(t, probe.spans.Ended(), 0)
	testza.AssertLen(t, probe.durations(t, telemetry.MetricClientDuration), 0)
}
