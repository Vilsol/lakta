package otel

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/slox"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	otellog "go.opentelemetry.io/otel/log"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	headerTraceparent = "traceparent"
	warnDefaultName   = "default service name"
)

func initModule(t *testing.T, ctx context.Context, m *Module) {
	t.Helper()

	testza.AssertNil(t, lakta.InitModule(ctx, m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
}

// sortedFields exists because a composite propagator reports its fields in no fixed order.
func sortedFields(propagator propagation.TextMapPropagator) []string {
	return slices.Sorted(slices.Values(propagator.Fields()))
}

// injects reports whether propagator writes the trace context of a sampled span.
func injects(t *testing.T, propagator propagation.TextMapPropagator) bool {
	t.Helper()

	ctx, span := sdktrace.NewTracerProvider().Tracer("t").Start(t.Context(), "op")
	defer span.End()

	carrier := propagation.MapCarrier{}
	propagator.Inject(ctx, carrier)

	return carrier.Get(headerTraceparent) != ""
}

// The transports take the propagator from DI, so an instance that leaves the
// process-wide state alone must still hand its own out.
//
//nolint:paralleltest // asserts on global OTel state; serial by design
func TestInit_ProvidesThePropagatorWithoutTheGlobals(t *testing.T) {
	marker := markGlobals(t)

	h := testkit.NewHarness(t)
	initModule(t, h.Ctx(), allSignals(func(c *Config) { c.Global = false }))

	propagator, err := lakta.Invoke[propagation.TextMapPropagator](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{headerTraceparent, "tracestate"}, sortedFields(propagator))
	testza.AssertTrue(t, injects(t, propagator))

	marker.assertCurrent(t)
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestInit_DisabledStillProvidesThePropagator(t *testing.T) {
	marker := markGlobals(t)

	h := testkit.NewHarness(t)
	initModule(t, h.Ctx(), NewModule(func(c *Config) { c.Enabled = false }))

	propagator, err := lakta.Invoke[propagation.TextMapPropagator](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertTrue(t, injects(t, propagator))

	marker.assertCurrent(t)
}

// A setup function hands nothing back but a shutdown, so what it installed
// process-wide is what DI must hold: the modules read DI first.
//
//nolint:paralleltest // asserts on global OTel state; serial by design
func TestInit_SetupFnProvidesWhatItInstalled(t *testing.T) {
	markGlobals(t)

	installed := otelGlobals{
		tracer:     sdktrace.NewTracerProvider(),
		meter:      sdkmetric.NewMeterProvider(),
		propagator: propagation.TraceContext{},
	}

	h := testkit.NewHarness(t)
	initModule(t, h.Ctx(), NewModule(
		func(c *Config) { c.ServiceName = "orders" },
		WithSetupFn(func(context.Context, string) (func(context.Context) error, error) {
			otel.SetTracerProvider(installed.tracer)
			otel.SetMeterProvider(installed.meter)
			otel.SetTextMapPropagator(installed.propagator)

			return func(context.Context) error { return nil }, nil
		}),
	))

	tracer, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertTrue(t, tracer == installed.tracer, "tracer provider")

	meter, err := lakta.Invoke[otelmetric.MeterProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertTrue(t, meter == installed.meter, "meter provider")

	propagator, err := lakta.Invoke[propagation.TextMapPropagator](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, sortedFields(installed.propagator), sortedFields(propagator))

	_, err = lakta.Invoke[otellog.LoggerProvider](h.Ctx())
	testza.AssertNil(t, err)

	_, err = lakta.Invoke[*prometheus.Registry](h.Ctx())
	testza.AssertNil(t, err)
}

// otelpgx creates this histogram, in seconds, without boundaries.
//
//nolint:paralleltest // setup mutates OTel globals
func TestView_DBOperationDurationGetsSecondsBoundaries(t *testing.T) {
	markGlobals(t)

	h := testkit.NewHarness(t)
	initModule(t, h.Ctx(), allSignals())

	meter, err := lakta.Invoke[otelmetric.MeterProvider](h.Ctx())
	testza.AssertNil(t, err)

	histogram, err := meter.Meter("github.com/exaring/otelpgx").Float64Histogram("db.client.operation.duration", otelmetric.WithUnit("s"))
	testza.AssertNil(t, err)
	histogram.Record(t.Context(), 0.003)

	registry, err := lakta.Invoke[*prometheus.Registry](h.Ctx())
	testza.AssertNil(t, err)

	families, err := registry.Gather()
	testza.AssertNil(t, err)

	var bounds []float64

	for _, family := range families {
		if family.GetName() != "db_client_operation_duration_seconds" {
			continue
		}
		for _, bucket := range family.GetMetric()[0].GetHistogram().GetBucket() {
			bounds = append(bounds, bucket.GetUpperBound())
		}
	}

	testza.AssertEqual(t, dbOperationBuckets, bounds)
}

// A latency bucket names a trace that landed in it, so a dashboard can jump
// from a slow bucket to a request that was slow. The management server exposes
// it to a scraper that asks for OpenMetrics.
//
//nolint:paralleltest // setup mutates OTel globals
func TestExemplar_ASampledRequestLeavesItsTraceIDOnItsBucket(t *testing.T) {
	markGlobals(t)

	h := testkit.NewHarness(t)
	initModule(t, h.Ctx(), allSignals(func(c *Config) { c.Global = false }))

	// As a transport's telemetry slot takes them.
	tp, err := lakta.Invoke[lakta.Optional[oteltrace.TracerProvider]](h.Ctx())
	testza.AssertNil(t, err)
	mp, err := lakta.Invoke[lakta.Optional[otelmetric.MeterProvider]](h.Ctx())
	testza.AssertNil(t, err)
	propagator, err := lakta.Invoke[lakta.Optional[propagation.TextMapPropagator]](h.Ctx())
	testza.AssertNil(t, err)

	server, err := telemetry.NewServer(telemetry.ProvidersFrom(tp, mp, propagator), "fiber", "public")
	testza.AssertNil(t, err)

	ctx, call := server.Start(t.Context(), "GET /orders/:id", "GET /orders/:id", nil)
	traceID := oteltrace.SpanContextFromContext(ctx).TraceID().String()
	call.End("", nil)

	registry, err := lakta.Invoke[*prometheus.Registry](h.Ctx())
	testza.AssertNil(t, err)

	families, err := registry.Gather()
	testza.AssertNil(t, err)

	var exemplars []string

	for _, family := range families {
		if family.GetName() != "lakta_server_request_duration_seconds" {
			continue
		}
		for _, bucket := range family.GetMetric()[0].GetHistogram().GetBucket() {
			for _, label := range bucket.GetExemplar().GetLabel() {
				if label.GetName() == "trace_id" {
					exemplars = append(exemplars, label.GetValue())
				}
			}
		}
	}

	testza.AssertEqual(t, []string{traceID}, exemplars)
}

//nolint:paralleltest // setup mutates OTel globals
func TestInit_WarnsWhenExportingUnderTheDefaultServiceName(t *testing.T) {
	noExport := map[string]string{signalTraces: exporterNone, signalMetrics: exporterNone, signalLogs: exporterNone}

	cases := map[string]struct {
		option Option
		warns  int
	}{
		"exported under the default name": {option: func(*Config) {}, warns: 1},
		"exported under its own name":     {option: func(c *Config) { c.ServiceName = "orders" }, warns: 0},
		"nothing exported":                {option: func(c *Config) { c.Exporters = noExport }, warns: 0},
		"disabled":                        {option: func(c *Config) { c.Enabled = false }, warns: 0},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			markGlobals(t)

			var logs bytes.Buffer

			ctx := slox.Into(testkit.NewHarness(t).Ctx(), slog.New(slog.NewTextHandler(&logs, nil)))
			initModule(t, ctx, allSignals(tc.option))

			testza.AssertEqual(t, tc.warns, strings.Count(logs.String(), warnDefaultName), logs.String())
			if tc.warns > 0 {
				testza.AssertContains(t, logs.String(), "modules.otel.otel.default.service_name")
			}
		})
	}
}
