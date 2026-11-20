package otel

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
	"go.opentelemetry.io/otel"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	instanceApp   = "app"
	instanceAudit = "audit"
)

// otelGlobals is the process-wide state a global instance owns.
type otelGlobals struct {
	tracer     oteltrace.TracerProvider
	meter      otelmetric.MeterProvider
	logger     otellog.LoggerProvider
	propagator propagation.TextMapPropagator
}

func (g otelGlobals) install() {
	otel.SetTracerProvider(g.tracer)
	otel.SetMeterProvider(g.meter)
	global.SetLoggerProvider(g.logger)
	otel.SetTextMapPropagator(g.propagator)
}

// assertCurrent checks the globals are exactly g. The propagator is compared
// by its fields, sorted: a composite propagator is a slice, which cannot be
// compared, and lists its fields in no fixed order.
func (g otelGlobals) assertCurrent(t *testing.T) {
	t.Helper()

	testza.AssertTrue(t, otel.GetTracerProvider() == g.tracer, "tracer provider")
	testza.AssertTrue(t, otel.GetMeterProvider() == g.meter, "meter provider")
	testza.AssertTrue(t, global.GetLoggerProvider() == g.logger, "logger provider")
	testza.AssertEqual(t, slices.Sorted(slices.Values(g.propagator.Fields())), slices.Sorted(slices.Values(otel.GetTextMapPropagator().Fields())))
}

// markGlobals installs known providers as the OTel globals, so a test can tell
// whether a module replaced them, and puts the previous ones back afterwards.
func markGlobals(t *testing.T) otelGlobals {
	t.Helper()

	previous := otelGlobals{
		tracer:     otel.GetTracerProvider(),
		meter:      otel.GetMeterProvider(),
		logger:     global.GetLoggerProvider(),
		propagator: otel.GetTextMapPropagator(),
	}
	t.Cleanup(previous.install)

	marker := otelGlobals{
		tracer:     sdktrace.NewTracerProvider(),
		meter:      sdkmetric.NewMeterProvider(),
		logger:     sdklog.NewLoggerProvider(),
		propagator: propagation.Baggage{},
	}
	marker.install()

	return marker
}

// allSignals builds an instance with a real provider for every signal and no
// network exporter, propagating trace context only.
func allSignals(options ...Option) *Module {
	return NewModule(append([]Option{
		WithTraceExporter(tracetest.NewInMemoryExporter()),
		WithMetricExporter(noopMetricExporter{}),
		WithLogExporter(noopLogExporter{}),
		WithPropagators(propagation.TraceContext{}),
	}, options...)...)
}

// runInstances runs modules in one runtime until every provider is registered
// and returns the globals each instance would own.
func runInstances(t *testing.T, modules ...lakta.Module) (map[string]otelGlobals, error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	owned := make(map[string]otelGlobals)

	probe := lakta.Provide(func(
		tracers lakta.Instances[oteltrace.TracerProvider],
		meters lakta.Instances[otelmetric.MeterProvider],
		loggers lakta.Instances[otellog.LoggerProvider],
	) (*struct{}, error) {
		defer cancel()

		for _, name := range tracers.Names() {
			tracer, err := tracers.Get(name)
			if err != nil {
				return nil, fmt.Errorf("%w", err)
			}
			meter, err := meters.Get(name)
			if err != nil {
				return nil, fmt.Errorf("%w", err)
			}
			logger, err := loggers.Get(name)
			if err != nil {
				return nil, fmt.Errorf("%w", err)
			}

			owned[name] = otelGlobals{tracer: tracer, meter: meter, logger: logger, propagator: propagation.TraceContext{}}
		}

		return &struct{}{}, nil
	})

	rt := lakta.NewRuntime(append(modules, probe)...)
	testza.AssertNil(t, rt.Validate())

	return owned, rt.RunContext(ctx) //nolint:wrapcheck // tests assert on the runtime's own error
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestGlobal_SingleInstanceSetsGlobals(t *testing.T) {
	markGlobals(t)

	owned, err := runInstances(t, allSignals())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, 1, len(owned))

	owned[lakta.DefaultInstance].assertCurrent(t)
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestGlobal_GlobalsBelongToTheGlobalInstance(t *testing.T) {
	markGlobals(t)

	// The non-global instance inits last: it would win the globals if it set them.
	owned, err := runInstances(
		t,
		allSignals(WithName(instanceApp)),
		allSignals(WithName(instanceAudit), func(c *Config) { c.Global = false }),
	)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, 2, len(owned))

	owned[instanceApp].assertCurrent(t)
	testza.AssertFalse(t, owned[instanceApp].tracer == owned[instanceAudit].tracer)
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestGlobal_TwoGlobalInstancesFailStartup(t *testing.T) {
	markGlobals(t)

	_, err := runInstances(t, allSignals(WithName(instanceApp)), allSignals(WithName(instanceAudit)))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `"app" and "audit"`)
	testza.AssertContains(t, err.Error(), "global: false")
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestGlobal_ConfigKeyLeavesGlobalsAlone(t *testing.T) {
	marker := markGlobals(t)

	h := testkit.NewHarness(t).WithData(map[string]any{
		"modules": map[string]any{
			"otel": map[string]any{
				"otel": map[string]any{
					"default": map[string]any{"global": false},
				},
			},
		},
	})

	m := allSignals()
	testza.AssertNil(t, m.LoadConfig(lakta.MustInvoke[*koanf.Koanf](h.Ctx())))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	testza.AssertFalse(t, m.Config().Global)
	marker.assertCurrent(t)

	tp, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
	testza.AssertNil(t, err)
	_, isSDK := tp.(*sdktrace.TracerProvider)
	testza.AssertTrue(t, isSDK)
}

//nolint:paralleltest // asserts on global OTel state; serial by design
func TestGlobal_FailOpenLeavesGlobalsAloneWhenNotGlobal(t *testing.T) {
	marker := markGlobals(t)

	m := NewModule(
		func(c *Config) { c.Global = false },
		WithSetupFn(func(context.Context, string) (func(context.Context) error, error) {
			return nil, errors.New("collector exploded")
		}),
	)
	testza.AssertNil(t, lakta.InitModule(testkit.NewHarness(t).Ctx(), m))

	marker.assertCurrent(t)
}
