package otel_test

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/otel"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/prometheus/client_golang/prometheus"
	otelmetric "go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const exporterNone = "none"

func noExporters() map[string]string {
	return map[string]string{"traces": exporterNone, "metrics": exporterNone, "logs": exporterNone}
}

//nolint:paralleltest // setup mutates OTel globals
func TestExportersNone_KeepsRecordingSpansAndPrometheus(t *testing.T) {
	h := testkit.NewHarness(t)
	m := otel.NewModule(func(c *otel.Config) { c.Exporters = noExporters() })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	tp, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
	testza.AssertNil(t, err)
	_, span := tp.Tracer("t").Start(t.Context(), "op")
	testza.AssertTrue(t, span.IsRecording())
	span.End()

	mp, err := lakta.Invoke[otelmetric.MeterProvider](h.Ctx())
	testza.AssertNil(t, err)
	counter, err := mp.Meter("t").Int64Counter("errs_test_total")
	testza.AssertNil(t, err)
	counter.Add(t.Context(), 3)

	reg, err := lakta.Invoke[*prometheus.Registry](h.Ctx())
	testza.AssertNil(t, err)
	families, err := reg.Gather()
	testza.AssertNil(t, err)

	found := false
	for _, f := range families {
		if f.GetName() == "errs_test_total" {
			found = true
		}
	}
	testza.AssertTrue(t, found, "counter must be exposed on the private registry")
}

//nolint:paralleltest // setup mutates OTel globals
func TestExportersNone_ShutdownDoesNotWaitOnCollector(t *testing.T) {
	h := testkit.NewHarness(t)
	m := otel.NewModule(func(c *otel.Config) { c.Exporters = noExporters() })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	start := time.Now()
	testza.AssertNil(t, m.Shutdown(context.Background()))
	testza.AssertTrue(t, time.Since(start) < time.Second)
}

// A collector that never answers must neither hold the process for the
// runtime's whole shutdown window nor turn a clean stop into a failed exit.
//
//nolint:paralleltest // setup mutates OTel globals
func TestUnreachableCollector_ShutdownIsBoundedAndCleanUnlessRequired(t *testing.T) {
	for name, required := range map[string]bool{"optional": false, "required": true} {
		h := testkit.NewHarness(t)
		m := otel.NewModule(func(c *otel.Config) {
			c.Endpoint = "127.0.0.1:1"
			c.Insecure = true
			c.ShutdownTimeout = 300 * time.Millisecond
			c.Required = required
		})
		testza.AssertNil(t, lakta.InitModule(h.Ctx(), m), name)

		tp, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
		testza.AssertNil(t, err, name)
		_, span := tp.Tracer("t").Start(t.Context(), "op")
		span.End()

		start := time.Now()
		err = m.Shutdown(context.Background())
		testza.AssertTrue(t, time.Since(start) < 3*time.Second, name)

		if required {
			testza.AssertNotNil(t, err, name)
		} else {
			testza.AssertNil(t, err, name)
		}
	}
}

//nolint:paralleltest // setup mutates OTel globals
func TestDisabled_StillProvidesRegistry(t *testing.T) {
	h := testkit.NewHarness(t)
	m := otel.NewModule(func(c *otel.Config) { c.Enabled = false })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	reg, err := lakta.Invoke[*prometheus.Registry](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, reg)
}

// An unknown exporter fails config validation, before Init and whether or not
// telemetry is required.
func TestUnknownExporterRejected(t *testing.T) {
	t.Parallel()

	m := otel.NewModule(func(c *otel.Config) { c.Exporters = map[string]string{"traces": "zipkin"} })

	err := m.ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `exporters.traces: unknown exporter "zipkin"`)
}

//nolint:paralleltest // setup mutates OTel globals
func TestOtelModule_TwoInstancesInOneRuntime(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		registries lakta.Instances[*prometheus.Registry]
		tracers    lakta.Instances[oteltrace.TracerProvider]
	)

	probe := lakta.Provide(func(r lakta.Instances[*prometheus.Registry], tp lakta.Instances[oteltrace.TracerProvider]) *struct{} {
		registries, tracers = r, tp
		cancel()
		return &struct{}{}
	})

	err := lakta.NewRuntime(
		otel.NewModule(otel.WithName("app"), func(c *otel.Config) { c.Exporters = noExporters() }),
		otel.NewModule(otel.WithName("audit"), func(c *otel.Config) {
			c.Exporters = noExporters()
			c.Global = false
		}),
		probe,
	).RunContext(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"app", "audit"}, registries.Names())
	testza.AssertEqual(t, []string{"app", "audit"}, tracers.Names())

	app, err := registries.Get("app")
	testza.AssertNil(t, err)
	audit, err := registries.Get("audit")
	testza.AssertNil(t, err)
	testza.AssertFalse(t, app == audit)
}
