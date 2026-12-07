package connectclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	connectclient "github.com/Vilsol/lakta/pkg/http/connect/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	billing       = "billing"
	echoSpan      = "test.Svc/Echo"
	errorCodeAttr = "rpc.connect_rpc.error_code"
	traceparent   = "Traceparent"
	msgMissing    = "missing"
	msgBroken     = "broken"
	codeNotFound  = "NOT_FOUND"
)

// otelProbe collects what the modules emit. Its providers reach them through
// DI, as the otel module's would.
type otelProbe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer oteltrace.TracerProvider
	meter  otelmetric.MeterProvider
}

func newOtelProbe() *otelProbe {
	p := &otelProbe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.meter = sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader))

	return p
}

// harness is a DI context holding the probe's providers.
func (p *otelProbe) harness(t *testing.T) *testkit.Harness {
	t.Helper()

	h := testkit.NewHarness(t)
	testkit.WithValue(h, p.tracer)
	testkit.WithValue(h, p.meter)
	testkit.WithValue[propagation.TextMapPropagator](h, propagation.TraceContext{})

	return h
}

// calls returns how many calls each series of the client duration histogram
// counted, keyed by procedure and code, after checking its other attributes.
func (p *otelProbe) calls(t *testing.T) map[[2]string]uint64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(t.Context(), &collected))

	counts := map[[2]string]uint64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			data, ok := m.Data.(metricdata.Histogram[float64])
			if !ok || m.Name != telemetry.MetricClientDuration {
				continue
			}
			for _, dp := range data.DataPoints {
				attrs := map[string]string{}
				for _, kv := range dp.Attributes.ToSlice() {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				testza.AssertEqual(t, map[string]string{
					telemetry.AttrTransport: "connect", telemetry.AttrInstance: billing,
					telemetry.AttrProcedure: attrs[telemetry.AttrProcedure], telemetry.AttrCode: attrs[telemetry.AttrCode],
				}, attrs)
				counts[[2]string{attrs[telemetry.AttrProcedure], attrs[telemetry.AttrCode]}] += dp.Count
			}
		}
	}

	return counts
}

func (p *otelProbe) spansOf(kind oteltrace.SpanKind) []sdktrace.ReadOnlySpan {
	var spans []sdktrace.ReadOnlySpan
	for _, span := range p.spans.Ended() {
		if span.SpanKind() == kind {
			spans = append(spans, span)
		}
	}

	return spans
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

func exceptions(span sdktrace.ReadOnlySpan) int {
	count := 0
	for _, event := range span.Events() {
		if event.Name == "exception" {
			count++
		}
	}

	return count
}

// probed is a client named billing against e, with a probe behind it.
func probed(t *testing.T, e *env, opts ...connectclient.Option) (*connectclient.Client, *otelProbe) {
	t.Helper()

	p := newOtelProbe()

	return e.clientIn(t, p.harness(t), append([]connectclient.Option{connectclient.WithName(billing)}, opts...)...), p
}

// laktaServer runs a Connect server module that answers by the request
// message, and returns its base URL.
func laktaServer(t *testing.T, p *otelProbe) string {
	t.Helper()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		connectmod.WithService(func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
			return procedure, connect.NewUnaryHandler(procedure,
				func(_ context.Context, req *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
					switch req.Msg.GetValue() {
					case msgMissing:
						return nil, apperrors.NotFound("no such invoice")
					case msgBroken:
						return nil, apperrors.Internal("ledger write failed").WithCause(errSecret)
					}
					return connect.NewResponse(req.Msg), nil
				}, opts...)
		}),
		connectmod.WithService(func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
			return streamProcedure, connect.NewServerStreamHandler(streamProcedure,
				func(_ context.Context, req *connect.Request[wrapperspb.StringValue], stream *connect.ServerStream[wrapperspb.StringValue]) error {
					return stream.Send(req.Msg)
				}, opts...)
		}),
	)
	providers := lakta.Provide(func() (oteltrace.TracerProvider, otelmetric.MeterProvider, propagation.TextMapPropagator) {
		return p.tracer, p.meter, propagation.TraceContext{}
	})
	testkit.NewRuntimeHarness(t, providers, m)

	return "http://" + testkit.WaitForAddr(t, m).String()
}

// laktaClient is a client module named billing calling base in plaintext.
func laktaClient(t *testing.T, p *otelProbe, base string) *connectclient.Client {
	t.Helper()

	h := p.harness(t)
	lakta.ProvideValue(h.Ctx(), config.Profile("test"))

	m := connectclient.NewModule(connectclient.WithName(billing), func(c *connectclient.Config) { c.BaseURL = base })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	return m.Client()
}

func rpc(c *connectclient.Client, procedure string) *connect.Client[wrapperspb.StringValue, wrapperspb.StringValue] {
	return connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](c.HTTPClient(), c.BaseURL()+procedure, c.Options()...)
}

func send(ctx context.Context, c *connectclient.Client, message string) error {
	_, err := rpc(c, procedure).CallUnary(ctx, connect.NewRequest(wrapperspb.String(message)))
	return err //nolint:wrapcheck // tests inspect the raw error
}

func TestTelemetry_ServerAndClientShareOneTrace(t *testing.T) {
	t.Parallel()

	p := newOtelProbe()
	base := laktaServer(t, p)
	client := laktaClient(t, p, base)

	testza.AssertNil(t, send(token(t), client, "hi"))

	servers, clients := p.spansOf(oteltrace.SpanKindServer), p.spansOf(oteltrace.SpanKindClient)
	testza.AssertLen(t, servers, 1)
	testza.AssertLen(t, clients, 1)
	testza.AssertEqual(t, clients[0].SpanContext().TraceID(), servers[0].SpanContext().TraceID())
	testza.AssertEqual(t, clients[0].SpanContext().SpanID(), servers[0].Parent().SpanID())

	testza.AssertEqual(t, echoSpan, clients[0].Name())
	testza.AssertEqual(t, echoSpan, servers[0].Name())
	testza.AssertEqual(t, codes.Unset, clients[0].Status().Code)

	host, _, err := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, map[string]string{
		telemetry.AttrTransport: "connect",
		telemetry.AttrInstance:  billing,
		telemetry.AttrProcedure: procedure,
		telemetry.AttrCode:      telemetry.CodeOK,
		"rpc.system":            "connect_rpc",
		"rpc.service":           "test.Svc",
		"rpc.method":            "Echo",
		"server.address":        host,
	}, spanAttrs(clients[0]))

	testza.AssertEqual(t, map[[2]string]uint64{{procedure, telemetry.CodeOK}: 1}, p.calls(t))
}

func TestTelemetry_ToAClientAnyFailureFailsTheSpan(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		message string
		code    string
		connect string
		server  codes.Code
	}{
		"a caller's mistake fails the client span and not the server's": {msgMissing, codeNotFound, "not_found", codes.Unset},
		"a fault of the callee fails both":                              {msgBroken, "INTERNAL", "internal", codes.Error},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newOtelProbe()
			client := laktaClient(t, p, laktaServer(t, p))

			err := send(token(t), client, tt.message)
			testza.AssertEqual(t, tt.code, string(apperrors.DownstreamCode(err)))
			// The callee's cause stays with the callee.
			testza.AssertNotContains(t, err.Error(), errSecret.Error())

			servers, clients := p.spansOf(oteltrace.SpanKindServer), p.spansOf(oteltrace.SpanKindClient)
			testza.AssertLen(t, servers, 1)
			testza.AssertLen(t, clients, 1)

			testza.AssertEqual(t, tt.server, servers[0].Status().Code)
			testza.AssertEqual(t, tt.code, spanAttrs(servers[0])[telemetry.AttrCode])

			testza.AssertEqual(t, codes.Error, clients[0].Status().Code)
			testza.AssertEqual(t, tt.code, clients[0].Status().Description)
			testza.AssertEqual(t, 1, exceptions(clients[0]))
			testza.AssertEqual(t, tt.connect, spanAttrs(clients[0])[errorCodeAttr])

			testza.AssertEqual(t, map[[2]string]uint64{{procedure, tt.code}: 1}, p.calls(t))
		})
	}
}

func TestTelemetry_ARetriedCallIsOneMeasurement(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	// Unavailable once, then fine.
	e.down.answer = func(context.Context) error {
		if e.down.calls.Load() == 1 {
			return connect.NewError(connect.CodeUnavailable, errSecret)
		}
		return nil
	}

	var attempts []string
	retry := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			attempts = append(attempts, req.Header().Get(traceparent))
			if resp, err := next(ctx, req); err == nil {
				return resp, nil
			}
			attempts = append(attempts, req.Header().Get(traceparent))

			return next(ctx, req)
		}
	})
	client, p := probed(t, e, connectclient.WithSlot(lakta.ClientSlotResilience, retry))

	testza.AssertNil(t, call(token(t), client))
	testza.AssertEqual(t, int32(2), e.down.calls.Load())

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)
	testza.AssertEqual(t, map[[2]string]uint64{{procedure, telemetry.CodeOK}: 1}, p.calls(t))

	// Both attempts belong to the one span, and the callee is told so.
	sent := "00-" + spans[0].SpanContext().TraceID().String() + "-" + spans[0].SpanContext().SpanID().String() + "-01"
	testza.AssertEqual(t, []string{sent, sent}, attempts)
	testza.AssertEqual(t, sent, e.down.last().Get(traceparent))
}

func TestTelemetry_AStreamIsOneMeasurementEndedWhenItIsRead(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	client, p := probed(t, e)

	stream, err := rpc(client, streamProcedure).CallServerStream(token(t), connect.NewRequest(wrapperspb.String("hi")))
	testza.AssertNil(t, err)

	testza.AssertTrue(t, stream.Receive())
	// A message is in, the stream is not over.
	testza.AssertLen(t, p.spans.Ended(), 0)

	testza.AssertFalse(t, stream.Receive())
	testza.AssertNil(t, stream.Err())
	testza.AssertNil(t, stream.Close())

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, strings.TrimPrefix(streamProcedure, "/"), spans[0].Name())
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)
	testza.AssertEqual(t, map[[2]string]uint64{{streamProcedure, telemetry.CodeOK}: 1}, p.calls(t))

	sent := spans[0].SpanContext().TraceID().String() + "-" + spans[0].SpanContext().SpanID().String()
	testza.AssertContains(t, e.down.last().Get(traceparent), sent)
}

func TestTelemetry_AStreamTheCallerClosesEarlyEndsThen(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	client, p := probed(t, e)

	stream := rpc(client, chatProcedure).CallBidiStream(token(t))
	testza.AssertNil(t, stream.Send(wrapperspb.String("hi")))
	testza.AssertNil(t, stream.CloseRequest())

	_, err := stream.Receive()
	testza.AssertNil(t, err)
	testza.AssertLen(t, p.spans.Ended(), 0)

	testza.AssertNil(t, stream.CloseResponse())
	// Reading on after the close is not a second call.
	_, err = stream.Receive()
	testza.AssertNotNil(t, err)

	testza.AssertLen(t, p.spans.Ended(), 1)
	testza.AssertEqual(t, map[[2]string]uint64{{chatProcedure, telemetry.CodeOK}: 1}, p.calls(t))
}

func TestTelemetry_AFailedStreamIsMeasuredUnderTheCalleesCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.fail = connect.CodeNotFound
	client, p := probed(t, e)

	err := callStream(token(t), client)
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, codes.Error, spans[0].Status().Code)
	testza.AssertEqual(t, "not_found", spanAttrs(spans[0])[errorCodeAttr])
	testza.AssertEqual(t, map[[2]string]uint64{{streamProcedure, codeNotFound}: 1}, p.calls(t))
}

func TestTelemetry_ACallTurnedAwayByTheClientIsMeasuredToo(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	client, p := probed(t, e)

	// No credentials chosen: the auth slot refuses without dialing.
	err := call(t.Context(), client)
	testza.AssertNotNil(t, err)
	testza.AssertNotNil(t, callStream(t.Context(), client))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())

	code := string(apperrors.CodeOf(err))
	testza.AssertEqual(t, map[[2]string]uint64{{procedure, code}: 1, {streamProcedure, code}: 1}, p.calls(t))

	for _, span := range p.spans.Ended() {
		testza.AssertEqual(t, codes.Error, span.Status().Code)
		// The callee was never asked, so there is no Connect code to report.
		_, answered := spanAttrs(span)[errorCodeAttr]
		testza.AssertFalse(t, answered)
	}
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	client, p := probed(t, e, connectclient.ReplaceSlot(lakta.ClientSlotTelemetry))

	testza.AssertNil(t, call(token(t), client))
	testza.AssertNil(t, callStream(token(t), client))

	testza.AssertLen(t, p.spans.Ended(), 0)
	testza.AssertLen(t, p.calls(t), 0)
	testza.AssertEqual(t, "", e.down.last().Get(traceparent))
}

// brokenMeters is a meter provider that cannot make a histogram.
type brokenMeters struct{ noop.MeterProvider }

//nolint:ireturn // the interface's signature
func (brokenMeters) Meter(string, ...otelmetric.MeterOption) otelmetric.Meter { return brokenMeter{} }

type brokenMeter struct{ noop.Meter }

//nolint:ireturn // the interface's signature
func (brokenMeter) Float64Histogram(string, ...otelmetric.Float64HistogramOption) (otelmetric.Float64Histogram, error) {
	return nil, io.ErrClosedPipe
}

func TestTelemetry_AFailedSetupFailsInit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	h := testkit.NewHarness(t)
	testkit.WithValue[otelmetric.MeterProvider](h, brokenMeters{})

	err := lakta.InitModule(h.Ctx(), e.module())
	testza.AssertNotNil(t, err)
	testza.AssertTrue(t, errors.Is(err, io.ErrClosedPipe))
}
