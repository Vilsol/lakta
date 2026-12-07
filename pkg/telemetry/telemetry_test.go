package telemetry_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	getOrder    = "GET /orders/:id"
	instance    = "public"
	transportFb = "fiber"
	cleanupJob  = "cleanup"

	sampleRequestID = "0192b7a4-7c1e-7d0a-9a5e-3f1c2b4d5e6f"
)

var errBroken = errors.New("pq: connection refused")

// probe collects what the instrumentation emits.
type probe struct {
	telemetry.Providers

	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func newProbe() *probe {
	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.Providers = telemetry.Providers{
		Tracer:     sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans)),
		Meter:      sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)),
		Propagator: propagation.TraceContext{},
	}

	return p
}

// point is one series of a histogram: its attributes and how many it counted.
type point struct {
	attrs map[string]string
	count uint64
	sum   float64
}

func (p *probe) histogram(t *testing.T, name string) (points []point, bounds []float64, unit string) { //nolint:nonamedreturns // three results of one lookup
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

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
				points, bounds = append(points, point{attrs: attrs, count: dp.Count, sum: dp.Sum}), dp.Bounds
			}
			unit = m.Unit
		}
	}

	return points, bounds, unit
}

func (p *probe) gauge(t *testing.T, name string) int64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

	var total int64
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if data, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == name {
				for _, dp := range data.DataPoints {
					total += dp.Value
				}
			}
		}
	}

	return total
}

func attrsOfEvent(event sdktrace.Event) map[string]string {
	attrs := map[string]string{}
	for _, kv := range event.Attributes {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

func attrsOf(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

func TestServer_MeasuresARequestUnderItsProcedureAndCode(t *testing.T) {
	t.Parallel()

	p := newProbe()
	server, err := telemetry.NewServer(p.Providers, transportFb, instance)
	testza.AssertNil(t, err)

	ctx, call := server.Start(t.Context(), getOrder, getOrder, nil, attribute.String("http.request.method", "GET"))
	testza.AssertEqual(t, int64(1), p.gauge(t, telemetry.MetricServerActive))

	// The request ID slot runs inside the telemetry slot and finds the span.
	lakta.WithRequestID(ctx, sampleRequestID)
	call.End("", nil, attribute.Int("http.response.status_code", 200))

	testza.AssertEqual(t, int64(0), p.gauge(t, telemetry.MetricServerActive))

	points, bounds, unit := p.histogram(t, telemetry.MetricServerDuration)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, uint64(1), points[0].count)
	testza.AssertEqual(t, map[string]string{
		telemetry.AttrTransport: transportFb, telemetry.AttrInstance: instance,
		telemetry.AttrProcedure: getOrder, telemetry.AttrCode: telemetry.CodeOK,
	}, points[0].attrs)
	testza.AssertEqual(t, "s", unit)
	// Boundaries a request duration in seconds can be read from.
	testza.AssertEqual(t, 0.005, bounds[0])
	testza.AssertEqual(t, 10.0, bounds[len(bounds)-1])

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, getOrder, spans[0].Name())
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)

	attrs := attrsOf(spans[0])
	testza.AssertEqual(t, telemetry.CodeOK, attrs[telemetry.AttrCode])
	testza.AssertEqual(t, instance, attrs[telemetry.AttrInstance])
	testza.AssertEqual(t, "GET", attrs["http.request.method"])
	testza.AssertEqual(t, "200", attrs["http.response.status_code"])
	testza.AssertEqual(t, sampleRequestID, attrs[lakta.RequestIDAttribute])
}

func TestServer_TheAnswerDecidesWhetherTheSpanFailed(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		code   apperrors.Code
		status codes.Code
	}{
		"a caller's mistake is not a failed span": {apperrors.CodeNotFound, codes.Unset},
		"a fault of the service is":               {apperrors.CodeInternal, codes.Error},
		"so is being unavailable":                 {apperrors.CodeUnavailable, codes.Error},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newProbe()
			server, err := telemetry.NewServer(p.Providers, transportFb, instance)
			testza.AssertNil(t, err)

			ctx, call := server.Start(t.Context(), getOrder, getOrder, nil)
			// The boundary reports what it told the caller and why; what the
			// outer slot was handed (an opaque error) is overridden by it.
			lakta.ReportOutcome(ctx, string(tt.code), apperrors.New(tt.code, "internal error").WithCause(errBroken))
			call.End(apperrors.CodeInternal, errors.New("internal error"))

			span := p.spans.Ended()[0]
			testza.AssertEqual(t, tt.status, span.Status().Code)
			testza.AssertEqual(t, string(tt.code), attrsOf(span)[telemetry.AttrCode])

			recorded := 0
			for _, event := range span.Events() {
				if event.Name == "exception" {
					recorded++
					// The cause, not the opaque text the caller was sent.
					testza.AssertContains(t, attrsOfEvent(event)["exception.message"], "connection refused")
				}
			}
			if tt.status == codes.Error {
				testza.AssertEqual(t, 1, recorded)
			} else {
				testza.AssertEqual(t, 0, recorded)
			}

			points, _, _ := p.histogram(t, telemetry.MetricServerDuration)
			testza.AssertEqual(t, string(tt.code), points[0].attrs[telemetry.AttrCode])
		})
	}
}

func TestServerAndClient_ShareOneTrace(t *testing.T) {
	t.Parallel()

	p := newProbe()
	client, err := telemetry.NewClient(p.Providers, "grpc", "billing")
	testza.AssertNil(t, err)
	server, err := telemetry.NewServer(p.Providers, "grpc", "default")
	testza.AssertNil(t, err)

	const procedure = "/billing.v1.Billing/Charge"

	headers := propagation.MapCarrier{}
	_, outbound := client.Start(lakta.WithRequestID(t.Context(), sampleRequestID), procedure, "billing.v1.Billing/Charge", headers)
	_, inbound := server.Start(context.Background(), procedure, "billing.v1.Billing/Charge", headers)
	inbound.End(apperrors.CodeNotFound, nil)
	// To a client any call that did not succeed has failed.
	outbound.End(apperrors.CodeNotFound, errors.New("downstream call failed"))

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 2)
	testza.AssertEqual(t, spans[1].SpanContext().TraceID(), spans[0].SpanContext().TraceID())
	testza.AssertEqual(t, spans[1].SpanContext().SpanID(), spans[0].Parent().SpanID())
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)
	testza.AssertEqual(t, codes.Error, spans[1].Status().Code)
	// A call made while serving a request is findable by that request's ID.
	testza.AssertEqual(t, sampleRequestID, attrsOf(spans[1])[lakta.RequestIDAttribute])

	points, _, _ := p.histogram(t, telemetry.MetricClientDuration)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, "billing", points[0].attrs[telemetry.AttrInstance])
	testza.AssertEqual(t, "NOT_FOUND", points[0].attrs[telemetry.AttrCode])
	// A client has no gauge of its own.
	testza.AssertEqual(t, int64(0), p.gauge(t, telemetry.MetricServerActive))
}

func TestTask_MeasuresEveryRunAndFailsTheSpanOfAFailedOne(t *testing.T) {
	t.Parallel()

	p := newProbe()
	mw, err := telemetry.Task(p.Providers)
	testza.AssertNil(t, err)

	task := lakta.Task{Kind: lakta.TaskJob, Name: cleanupJob, Instance: "default"}
	testza.AssertNil(t, mw(t.Context(), task, func(context.Context) error { return nil }))
	testza.AssertErrorIs(t, mw(t.Context(), task, func(context.Context) error { return errBroken }), errBroken)
	testza.AssertNotNil(t, mw(t.Context(), task, func(context.Context) error { return apperrors.NotFound("no such order") }))

	points, _, _ := p.histogram(t, telemetry.MetricTaskDuration)
	counts := map[string]uint64{}
	for _, pt := range points {
		testza.AssertEqual(t, lakta.TaskJob, pt.attrs[telemetry.AttrTaskKind])
		testza.AssertEqual(t, cleanupJob, pt.attrs[telemetry.AttrProcedure])
		counts[pt.attrs[telemetry.AttrCode]] += pt.count
	}
	testza.AssertEqual(t, map[string]uint64{telemetry.CodeOK: 1, "INTERNAL": 1, "NOT_FOUND": 1}, counts)

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 3)
	testza.AssertEqual(t, "job "+cleanupJob, spans[0].Name())
	testza.AssertEqual(t, codes.Unset, spans[0].Status().Code)
	testza.AssertEqual(t, codes.Error, spans[1].Status().Code)
	testza.AssertEqual(t, codes.Error, spans[2].Status().Code)
}

func TestTask_WithoutSpanRecordsTheMetricOnly(t *testing.T) {
	t.Parallel()

	p := newProbe()
	mw, err := telemetry.Task(p.Providers, telemetry.WithoutSpan())
	testza.AssertNil(t, err)

	testza.AssertNil(t, mw(t.Context(), lakta.Task{Kind: lakta.TaskActivity, Name: "charge"}, func(context.Context) error { return nil }))

	testza.AssertLen(t, p.spans.Ended(), 0)
	points, _, _ := p.histogram(t, telemetry.MetricTaskDuration)
	testza.AssertLen(t, points, 1)
}
