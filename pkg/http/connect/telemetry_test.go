package connect_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	testv1 "github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1"
	"github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1/testv1connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	publicInstance  = "public"
	transportName   = "connect"
	msgPanic        = "panic"
	echoSpan        = "test.v1.EchoService/Echo"
	errorCodeAttr   = "rpc.connect_rpc.error_code"
	codeNotFound    = "NOT_FOUND"
	codeInternal    = "INTERNAL"
	msgNotFound     = "notfound"
	msgInternal     = "internal"
	inboundTraceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
	inboundSpanID   = "00f067aa0ba902b7"
	traceparentName = "traceparent"
)

// probe collects what the server emits. Its providers reach the module
// through DI, as the otel module's would.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func newProbe() *probe {
	return &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
}

func (p *probe) module() lakta.Module { //nolint:ireturn // what lakta.Provide returns
	return lakta.Provide(func() (oteltrace.TracerProvider, otelmetric.MeterProvider, propagation.TextMapPropagator) {
		return sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans)),
			sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)),
			propagation.TraceContext{}
	})
}

// collect returns the series of the request duration histogram, how many
// requests each counted, and the sum of the active-requests gauge.
func (p *probe) collect(t *testing.T) (map[[2]string]uint64, []map[string]string, int64) {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(t.Context(), &collected))

	counts := map[[2]string]uint64{}
	var series []map[string]string
	var active int64

	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Histogram[float64]:
				testza.AssertEqual(t, telemetry.MetricServerDuration, m.Name)
				for _, dp := range data.DataPoints {
					attrs := map[string]string{}
					for _, kv := range dp.Attributes.ToSlice() {
						attrs[string(kv.Key)] = kv.Value.AsString()
					}
					series = append(series, attrs)
					counts[[2]string{attrs[telemetry.AttrProcedure], attrs[telemetry.AttrCode]}] += dp.Count
				}
			case metricdata.Sum[int64]:
				testza.AssertEqual(t, telemetry.MetricServerActive, m.Name)
				for _, dp := range data.DataPoints {
					active += dp.Value
				}
			default:
				t.Fatalf("unexpected metric %s", m.Name)
			}
		}
	}

	return counts, series, active
}

// startProbed runs the behavior service on an instance named public with a
// probe behind it.
func startProbed(t *testing.T, opts ...connectmod.Option) (string, *probe) {
	t.Helper()

	p := newProbe()
	m := connectmod.NewModule(append([]connectmod.Option{
		connectmod.WithName(publicInstance),
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithService(func(_ context.Context, hopts []connect.HandlerOption) (string, http.Handler) {
			return testv1connect.NewEchoServiceHandler(behaviorServer{}, hopts...)
		}),
	}, opts...)...)
	testkit.NewRuntimeHarness(t, loggerModule(&syncBuffer{}), p.module(), m)

	return "http://" + testkit.WaitForAddr(t, m).String(), p
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

func exceptionMessages(span sdktrace.ReadOnlySpan) []string {
	var messages []string
	for _, event := range span.Events() {
		if event.Name != "exception" {
			continue
		}
		for _, kv := range event.Attributes {
			if kv.Key == "exception.message" {
				messages = append(messages, kv.Value.AsString())
			}
		}
	}

	return messages
}

func TestTelemetry_MeasuresEveryCallUnderItsProcedureAndCode(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t)

	_, err := echo(t, base, "hi")
	testza.AssertNil(t, err)
	_, err = echo(t, base, msgNotFound)
	testza.AssertEqual(t, connect.CodeNotFound, connect.CodeOf(err))
	_, err = echo(t, base, msgInternal)
	testza.AssertEqual(t, connect.CodeInternal, connect.CodeOf(err))

	counts, series, active := p.collect(t)
	procedure := testv1connect.EchoServiceEchoProcedure
	testza.AssertEqual(t, map[[2]string]uint64{
		{procedure, telemetry.CodeOK}: 1, {procedure, codeNotFound}: 1, {procedure, codeInternal}: 1,
	}, counts)
	for _, attrs := range series {
		testza.AssertEqual(t, map[string]string{
			telemetry.AttrTransport: transportName, telemetry.AttrInstance: publicInstance,
			telemetry.AttrProcedure: procedure, telemetry.AttrCode: attrs[telemetry.AttrCode],
		}, attrs)
	}
	testza.AssertEqual(t, int64(0), active)
}

func TestTelemetry_SpanDescribesTheCallAndNotTheCaller(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t)

	resp, err := echo(t, base, "hi")
	testza.AssertNil(t, err)

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, echoSpan, spans[0].Name())
	testza.AssertEqual(t, oteltrace.SpanKindServer, spans[0].SpanKind())
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)

	// Nothing of the caller's address, which no dashboard can group by.
	testza.AssertEqual(t, map[string]string{
		telemetry.AttrTransport:  transportName,
		telemetry.AttrInstance:   publicInstance,
		telemetry.AttrProcedure:  testv1connect.EchoServiceEchoProcedure,
		telemetry.AttrCode:       telemetry.CodeOK,
		"rpc.system":             "connect_rpc",
		"rpc.service":            testv1connect.EchoServiceName,
		"rpc.method":             "Echo",
		lakta.RequestIDAttribute: resp.Header().Get(connectmod.RequestIDHeader),
	}, spanAttrs(spans[0]))
	testza.AssertNotEqual(t, "", resp.Header().Get(connectmod.RequestIDHeader))
}

func TestTelemetry_TheAnswerDecidesWhetherTheSpanFailed(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		message   string
		code      string
		connect   string
		status    codes.Code
		exception []string
	}{
		"a caller's mistake is not a failed span": {msgNotFound, codeNotFound, "not_found", codes.Unset, nil},
		"a Connect error passed through is the answer it carries": {
			"native", "FAILED_PRECONDITION", "failed_precondition", codes.Unset, nil,
		},
		// The span has the cause; the caller is told "internal error".
		"an internal failure is, and its cause is recorded": {msgInternal, codeInternal, msgInternal, codes.Error, []string{"pq: connection refused"}},
		"so is an error the service does not know":          {"foreign", codeInternal, msgInternal, codes.Error, []string{foreignError{}.Error()}},
		"and a panic": {msgPanic, codeInternal, msgInternal, codes.Error, []string{"panic in connect handler: secret-panic-value"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			base, p := startProbed(t)

			_, err := echo(t, base, tt.message)
			testza.AssertNotNil(t, err)
			for _, recorded := range tt.exception {
				testza.AssertNotContains(t, err.Error(), recorded)
			}

			spans := p.spans.Ended()
			testza.AssertLen(t, spans, 1)
			testza.AssertEqual(t, tt.status, spans[0].Status().Code)
			testza.AssertEqual(t, tt.exception, exceptionMessages(spans[0]))

			attrs := spanAttrs(spans[0])
			testza.AssertEqual(t, tt.code, attrs[telemetry.AttrCode])
			testza.AssertEqual(t, tt.connect, attrs[errorCodeAttr])
		})
	}
}

func TestTelemetry_ContinuesTheCallersTrace(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t)

	req := connect.NewRequest(&testv1.EchoRequest{Message: "hi"})
	req.Header().Set(traceparentName, "00-"+inboundTraceID+"-"+inboundSpanID+"-01")
	_, err := testv1connect.NewEchoServiceClient(h2cClient(), base).Echo(t.Context(), req)
	testza.AssertNil(t, err)

	span := p.spans.Ended()[0]
	testza.AssertEqual(t, inboundTraceID, span.SpanContext().TraceID().String())
	testza.AssertEqual(t, inboundSpanID, span.Parent().SpanID().String())
	testza.AssertTrue(t, span.Parent().IsRemote())
}

func TestTelemetry_AStreamIsOneMeasurement(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t)

	stream, err := testv1connect.NewEchoServiceClient(h2cClient(), base).
		EchoStream(t.Context(), connect.NewRequest(&testv1.EchoRequest{Message: "hi"}))
	testza.AssertNil(t, err)
	for stream.Receive() {
		testza.AssertEqual(t, "hi", stream.Msg().GetMessage())
	}
	testza.AssertNil(t, stream.Err())
	testza.AssertNil(t, stream.Close())

	procedure := testv1connect.EchoServiceEchoStreamProcedure
	counts, _, active := p.collect(t)
	testza.AssertEqual(t, map[[2]string]uint64{{procedure, telemetry.CodeOK}: 1}, counts)
	testza.AssertEqual(t, int64(0), active)

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, strings.TrimPrefix(procedure, "/"), spans[0].Name())
	testza.AssertEqual(t, "EchoStream", spanAttrs(spans[0])["rpc.method"])
	testza.AssertNotEqual(t, "", spanAttrs(spans[0])[lakta.RequestIDAttribute])
}

func TestTelemetry_WithoutABoundaryTheReturnedErrorIsTheAnswer(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t, connectmod.ReplaceSlot(connectmod.SlotErrorBoundary))

	_, err := echo(t, base, "native")
	testza.AssertEqual(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

	counts, _, _ := p.collect(t)
	testza.AssertEqual(t, map[[2]string]uint64{{testv1connect.EchoServiceEchoProcedure, "FAILED_PRECONDITION"}: 1}, counts)
	testza.AssertEqual(t, codes.Unset, p.spans.Ended()[0].Status().Code)
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	base, p := startProbed(t, connectmod.ReplaceSlot(connectmod.SlotTelemetry))

	_, err := echo(t, base, "hi")
	testza.AssertNil(t, err)
	_, err = echo(t, base, msgInternal)
	testza.AssertNotNil(t, err)

	counts, _, _ := p.collect(t)
	testza.AssertLen(t, counts, 0)
	testza.AssertLen(t, p.spans.Ended(), 0)
}

func TestTelemetry_AHandlerOutsideTheSlotsIsNotMeasured(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithUnprotectedHandler(testv1connect.NewEchoServiceHandler(behaviorServer{})),
	)
	testkit.NewRuntimeHarness(t, p.module(), m)

	_, err := echo(t, "http://"+testkit.WaitForAddr(t, m).String(), "hi")
	testza.AssertNil(t, err)

	counts, _, _ := p.collect(t)
	testza.AssertLen(t, counts, 0)
	testza.AssertLen(t, p.spans.Ended(), 0)
}
