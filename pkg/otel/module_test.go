package otel_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/otel"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
	otellog "go.opentelemetry.io/otel/log"
	otelmetric "go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	signalLogs   = "logs"
	signalTraces = "traces"

	keyProtocol   = "protocol"
	keySignals    = "signals"
	keyExporters  = "exporters"
	keySampleRate = "sample_rate"
)

func TestOtelModule_InitWithSetupFn(t *testing.T) {
	t.Parallel()

	var initCalls atomic.Int32
	setupFn := func(_ context.Context, _ string) (func(context.Context) error, error) {
		initCalls.Add(1)
		return func(_ context.Context) error { return nil }, nil
	}

	h := testkit.NewRuntimeHarness(t, otel.NewModule(otel.WithSetupFn(setupFn)))
	testza.AssertNil(t, h.Shutdown())
	testza.AssertEqual(t, int32(1), initCalls.Load())
}

func TestOtelModule_ShutdownCallsReturnedFn(t *testing.T) {
	t.Parallel()

	var shutdownCalls atomic.Int32
	setupFn := func(_ context.Context, _ string) (func(context.Context) error, error) {
		return func(_ context.Context) error {
			shutdownCalls.Add(1)
			return nil
		}, nil
	}

	h := testkit.NewRuntimeHarness(t, otel.NewModule(otel.WithSetupFn(setupFn)))
	testza.AssertNil(t, h.Shutdown())
	testza.AssertEqual(t, int32(1), shutdownCalls.Load())
}

func TestOtelModule_SetupFnReceivesServiceName(t *testing.T) {
	t.Parallel()

	var gotName string
	setupFn := func(_ context.Context, name string) (func(context.Context) error, error) {
		gotName = name
		return func(_ context.Context) error { return nil }, nil
	}

	h := testkit.NewRuntimeHarness(t, otel.NewModule(
		otel.WithSetupFn(setupFn),
		func(c *otel.Config) { c.ServiceName = "my-svc" },
	))
	testza.AssertNil(t, h.Shutdown())
	testza.AssertEqual(t, "my-svc", gotName)
}

func TestOtelModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.otel.otel.default", otel.NewModule().ConfigPath())
}

func TestOtelModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", otel.NewModule().Name())
	testza.AssertEqual(t, "custom", otel.NewModule(otel.WithName("custom")).Name())
}

func TestOtelModule_Disabled(t *testing.T) {
	t.Parallel()

	var setupCalled atomic.Int32
	setupFn := func(_ context.Context, _ string) (func(context.Context) error, error) {
		setupCalled.Add(1)
		return func(_ context.Context) error { return nil }, nil
	}

	h := testkit.NewRuntimeHarness(t, otel.NewModule(
		func(c *otel.Config) { c.Enabled = false },
		otel.WithSetupFn(setupFn),
	))
	testza.AssertNil(t, h.Shutdown())
	testza.AssertEqual(t, int32(0), setupCalled.Load())
}

func TestOtelModule_DisabledRegistersNoopProviders(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := otel.NewModule(func(c *otel.Config) { c.Enabled = false })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	tp, err := lakta.Invoke[oteltrace.TracerProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, tp)

	mp, err := lakta.Invoke[otelmetric.MeterProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, mp)

	lp, err := lakta.Invoke[otellog.LoggerProvider](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, lp)
}

func TestOtelModule_DefaultConfig(t *testing.T) {
	t.Parallel()

	cfg := otel.NewDefaultConfig()
	testza.AssertEqual(t, "lakta", cfg.ServiceName)
	testza.AssertEqual(t, "grpc", cfg.Protocol)
	testza.AssertEqual(t, float64(1.0), cfg.SampleRate)
	testza.AssertEqual(t, time.Minute, cfg.MetricInterval)
	testza.AssertEqual(t, time.Second, cfg.RuntimeInterval)
	testza.AssertEqual(t, true, cfg.Enabled)
	testza.AssertEqual(t, []string{signalTraces, "metrics", signalLogs}, cfg.Signals)
	testza.AssertEqual(t, 2, len(cfg.Propagators))
}

func TestOtelModule_WithOptions(t *testing.T) {
	t.Parallel()

	cfg := otel.NewConfig(func(c *otel.Config) {
		c.ServiceName = "svc"
		c.ServiceVersion = "1.2.3"
		c.ServiceNamespace = "payments"
		c.Environment = "production"
		c.Endpoint = "localhost:4317"
		c.Protocol = "http/protobuf"
		c.Insecure = true
		c.Headers = map[string]string{"x-token": "abc"}
		c.SampleRate = 0.5
		c.MetricInterval = 30 * time.Second
		c.RuntimeInterval = 2 * time.Second
		c.Enabled = false
		c.Signals = []string{signalTraces}
	})

	testza.AssertEqual(t, "svc", cfg.ServiceName)
	testza.AssertEqual(t, "1.2.3", cfg.ServiceVersion)
	testza.AssertEqual(t, "payments", cfg.ServiceNamespace)
	testza.AssertEqual(t, "production", cfg.Environment)
	testza.AssertEqual(t, "localhost:4317", cfg.Endpoint)
	testza.AssertEqual(t, "http/protobuf", cfg.Protocol)
	testza.AssertEqual(t, true, cfg.Insecure)
	testza.AssertEqual(t, "abc", cfg.Headers["x-token"])
	testza.AssertEqual(t, 0.5, cfg.SampleRate)
	testza.AssertEqual(t, 30*time.Second, cfg.MetricInterval)
	testza.AssertEqual(t, 2*time.Second, cfg.RuntimeInterval)
	testza.AssertEqual(t, false, cfg.Enabled)
	testza.AssertEqual(t, []string{signalTraces}, cfg.Signals)
}

func TestOtelModule_KoanfLoad(t *testing.T) {
	t.Parallel()

	m := otel.NewModule()
	testza.AssertNil(t, m.LoadConfig(otelKoanf(t, map[string]any{
		"service_name":     "from-config",
		"service_version":  "2.0.0",
		"environment":      "staging",
		"endpoint":         "otelcol:4317",
		"insecure":         true,
		keySampleRate:      0.1,
		"metric_interval":  "30s",
		"runtime_interval": "5s",
		keySignals:         []any{signalTraces, signalLogs},
	})))

	testza.AssertEqual(t, "from-config", m.Config().ServiceName)
	testza.AssertEqual(t, "2.0.0", m.Config().ServiceVersion)
	testza.AssertEqual(t, "staging", m.Config().Environment)
	testza.AssertEqual(t, "otelcol:4317", m.Config().Endpoint)
	testza.AssertEqual(t, true, m.Config().Insecure)
	testza.AssertEqual(t, 0.1, m.Config().SampleRate)
	testza.AssertEqual(t, 30*time.Second, m.Config().MetricInterval)
	testza.AssertEqual(t, 5*time.Second, m.Config().RuntimeInterval)
	testza.AssertEqual(t, []string{signalTraces, signalLogs}, m.Config().Signals)
}

func otelKoanf(t *testing.T, section map[string]any) *koanf.Koanf {
	t.Helper()

	h := testkit.NewHarness(t).WithData(map[string]any{
		"modules": map[string]any{
			"otel": map[string]any{
				"otel": map[string]any{"default": section},
			},
		},
	})

	return lakta.MustInvoke[*koanf.Koanf](h.Ctx())
}

func TestOtelModule_UnknownConfigKeyFails(t *testing.T) {
	t.Parallel()

	err := otel.NewModule().LoadConfig(otelKoanf(t, map[string]any{"sampling_rate": 0.5}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.otel.otel.default.sampling_rate")
}

func TestOtelModule_ValidateConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		section map[string]any
		wantErr string
	}{
		{"defaults", map[string]any{}, ""},
		{"http protocol", map[string]any{keyProtocol: "http/json"}, ""},
		{"no signals", map[string]any{keySignals: []any{}}, ""},
		{"never sample", map[string]any{keySampleRate: 0}, ""},
		{"exporters", map[string]any{keyExporters: map[string]any{signalTraces: "otlp", signalLogs: exporterNone}}, ""},
		{"unknown protocol", map[string]any{keyProtocol: "zipkin"}, "protocol must be one of"},
		{"empty protocol", map[string]any{keyProtocol: ""}, "protocol must not be empty"},
		{"unknown signal", map[string]any{keySignals: []any{signalTraces, "profiles"}}, `signals: unknown signal "profiles"`},
		{"unknown exporter signal", map[string]any{keyExporters: map[string]any{"trace": "otlp"}}, `exporters: unknown signal "trace"`},
		{"unknown exporter", map[string]any{keyExporters: map[string]any{signalLogs: "stdout"}}, `exporters.logs: unknown exporter "stdout"`},
		{"sample rate above one", map[string]any{keySampleRate: 50}, "sample_rate must be between 0 and 1"},
		{"negative sample rate", map[string]any{keySampleRate: -0.1}, "sample_rate must be between 0 and 1"},
		{"zero metric interval", map[string]any{"metric_interval": "0s"}, "metric_interval must be positive"},
		{"zero runtime interval", map[string]any{"runtime_interval": "0s"}, "runtime_interval must be positive"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			m := otel.NewModule()
			testza.AssertNil(t, m.LoadConfig(otelKoanf(t, c.section)))

			err := m.ValidateConfig()
			if c.wantErr == "" {
				testza.AssertNil(t, err)
				return
			}

			testza.AssertNotNil(t, err)
			testza.AssertContains(t, err.Error(), c.wantErr)
		})
	}
}
