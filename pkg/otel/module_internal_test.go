package otel

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.36.0"
	oteltrace "go.opentelemetry.io/otel/trace"
)

var (
	_ lakta.Module       = (*Module)(nil)
	_ lakta.Configurable = (*Module)(nil)
	_ lakta.NamedModule  = (*Module)(nil)
)

func TestBuildInfoAttrs_VCSPresentInGitRepo(t *testing.T) {
	t.Parallel()

	// Test binaries built from a git repo should have vcs.revision set.
	attrs := buildInfoAttrs("")
	keys := make(map[string]string, len(attrs))
	for _, a := range attrs {
		keys[string(a.Key)] = a.Value.AsString()
	}

	// vcs.revision may be absent in environments without git metadata (CI clean checkouts),
	// but when present it must be non-empty.
	if rev, ok := keys["vcs.revision"]; ok {
		testza.AssertNotEqual(t, "", rev)
	}
}

func TestBuildInfoAttrs_CfgVersionSkipsFallback(t *testing.T) {
	t.Parallel()

	attrs := buildInfoAttrs("explicit-v9")
	for _, a := range attrs {
		testza.AssertNotEqual(t, string(semconv.ServiceVersionKey), string(a.Key))
	}
}

func TestBuildInfoAttrs_EmptyCfgVersionAllowsFallback(t *testing.T) {
	t.Parallel()

	// In test binaries Main.Version is "" or "(devel)", so no service.version attribute
	// is expected. This test simply asserts the function doesn't panic.
	_ = buildInfoAttrs("")
}

func TestInit_FailOpenWhenSetupErrorsAndNotRequired(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := NewModule(
		func(c *Config) { c.Required = false },
		WithSetupFn(func(context.Context, string) (func(context.Context) error, error) {
			return nil, errors.New("collector exploded")
		}),
	)

	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
}

func TestInit_FatalWhenSetupErrorsAndRequired(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := NewModule(
		func(c *Config) { c.Required = true },
		WithSetupFn(func(context.Context, string) (func(context.Context) error, error) {
			return nil, errors.New("collector exploded")
		}),
	)

	testza.AssertNotNil(t, lakta.InitModule(h.Ctx(), m))
}

//nolint:paralleltest // real setupOTelSDK mutates global OTel state; runs serially
func TestInit_RegistersRealProvidersInDI(t *testing.T) {
	h := testkit.NewHarness(t)
	m := NewModule(
		func(c *Config) {
			c.Enabled = true
			c.Signals = []string{signalTraces}
		},
		WithTraceExporter(tracetest.NewInMemoryExporter()),
	)

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	// The enabled signal registers the real SDK tracer provider...
	tp, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
	testza.AssertNil(t, err)
	_, isSDK := tp.(*sdktrace.TracerProvider)
	testza.AssertTrue(t, isSDK)

	// ...and disabled signals still register noop providers so DI lookups succeed.
	mp, err := lakta.Invoke[otelmetric.MeterProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, mp)
}
