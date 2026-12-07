package otel

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	protocolGRPC         = "grpc"
	protocolHTTPProtobuf = "http/protobuf"
	protocolHTTPJSON     = "http/json"

	signalTraces  = "traces"
	signalMetrics = "metrics"
	signalLogs    = "logs"

	exporterOTLP = "otlp"
	exporterNone = "none"
)

// Config represents configuration for OTEL [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// ServiceName specifies the OpenTelemetry service name.
	ServiceName string `koanf:"service_name"`

	// ServiceVersion is included as semconv.ServiceVersionKey in the resource.
	ServiceVersion string `koanf:"service_version"`

	// ServiceNamespace is included as semconv.ServiceNamespaceKey in the resource.
	ServiceNamespace string `koanf:"service_namespace"`

	// Environment is the deployment environment (e.g. "production", "staging").
	Environment string `koanf:"environment"`

	// Endpoint overrides the OTLP exporter endpoint. Empty uses the SDK default (env vars).
	Endpoint string `koanf:"endpoint"`

	// Protocol sets the OTLP transport. "http/json" is accepted for parity with
	// OTEL_EXPORTER_OTLP_PROTOCOL but is sent as "http/protobuf", the only HTTP
	// encoding the Go exporters implement.
	Protocol string `enum:"grpc,http/protobuf,http/json" koanf:"protocol"`

	// Insecure disables TLS on the OTLP connection — useful for local collectors.
	Insecure bool `koanf:"insecure"`

	// Headers are additional headers sent with every OTLP export (e.g. auth tokens).
	Headers map[string]string `koanf:"headers"`

	// SampleRate sets the trace sampling ratio, from 0.0 (never sample) to 1.0
	// (always sample).
	SampleRate float64 `koanf:"sample_rate"`

	// MetricInterval sets the periodic metric export interval; it must be positive.
	MetricInterval time.Duration `koanf:"metric_interval"`

	// RuntimeInterval sets the minimum Go runtime stats collection interval; it
	// must be positive.
	RuntimeInterval time.Duration `koanf:"runtime_interval"`

	// ShutdownTimeout bounds the last flush of buffered telemetry at shutdown,
	// so a collector that does not answer cannot hold the process for the
	// runtime's whole shutdown window; it must be positive. Unless Required is
	// set, a flush that fails is logged and the service still exits cleanly.
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout"`

	// Enabled controls whether OTEL is set up. When false, noop providers are registered.
	Enabled bool `koanf:"enabled"`

	// Required makes telemetry setup failures fatal. When false, setup failures
	// are logged and the app continues with noop providers.
	Required bool `koanf:"required"`

	// Global makes this instance also set the process-wide OpenTelemetry tracer,
	// meter and logger providers, propagator and error handler. Lakta's own
	// modules do not need it: they take the providers from DI. It is for what
	// reads the process-wide ones: instrumentation an application adds itself
	// without handing it a provider, and the OTLP log pipeline of the slog
	// module. Only one instance in a runtime may claim them: set it to false on
	// the others, which then serve their providers through DI only.
	Global bool `koanf:"global"`

	// Signals lists which telemetry signals to enable: "traces", "metrics", "logs".
	// An empty list enables none.
	Signals []string `koanf:"signals"`

	// Exporters selects the exporter per signal ("traces", "metrics", "logs"):
	// "otlp" or "none". When set, it replaces Signals: traces and metrics always
	// get an SDK provider (so spans record and trace IDs reach logs, and the
	// Prometheus registry is fed), with an OTLP exporter only for "otlp"; logs
	// get a provider only for "otlp". A signal left out means "none".
	Exporters map[string]string `koanf:"exporters"`

	// SetupFn overrides the default OTLP SDK setup. Useful for testing or custom
	// exporters. It installs what it builds as the process-wide providers and
	// propagator, and the module provides those through DI.
	SetupFn func(ctx context.Context, serviceName string) (func(context.Context) error, error) `koanf:"-"`

	// TraceExporter overrides the trace exporter; takes precedence over Protocol selection.
	TraceExporter sdktrace.SpanExporter `koanf:"-"`

	// MetricExporter overrides the metric exporter; takes precedence over Protocol selection.
	MetricExporter sdkmetric.Exporter `koanf:"-"`

	// LogExporter overrides the log exporter; takes precedence over Protocol selection.
	LogExporter sdklog.Exporter `koanf:"-"`

	// Propagators overrides the default composite text map propagator (TraceContext + Baggage).
	Propagators []propagation.TextMapPropagator `koanf:"-"`
}

const (
	defaultShutdownTimeout = 5 * time.Second

	// defaultServiceName is a placeholder: a service is expected to set its own.
	defaultServiceName = "lakta"
)

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:            config.DefaultInstanceName,
		ServiceName:     defaultServiceName,
		Protocol:        protocolGRPC,
		SampleRate:      1.0,
		MetricInterval:  time.Minute,
		RuntimeInterval: time.Second,
		ShutdownTimeout: defaultShutdownTimeout,
		Enabled:         true,
		Required:        false,
		Global:          true,
		Signals:         []string{signalTraces, signalMetrics, signalLogs},
		Propagators:     []propagation.TextMapPropagator{propagation.TraceContext{}, propagation.Baggage{}},
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// propagator is the one propagator the configured list makes.
func (c *Config) propagator() propagation.TextMapPropagator { //nolint:ireturn // what the OTel API takes
	return propagation.NewCompositeTextMapPropagator(c.Propagators...)
}

// Validate checks the value sets and ranges that tags cannot express.
func (c *Config) Validate() error {
	var problems []error

	if c.Protocol == "" {
		problems = append(problems, oops.Errorf("protocol must not be empty"))
	}

	signals := []string{signalTraces, signalMetrics, signalLogs}

	for _, signal := range c.Signals {
		if !slices.Contains(signals, signal) {
			problems = append(problems, oops.Errorf("signals: unknown signal %q (want traces, metrics or logs)", signal))
		}
	}

	for _, signal := range slices.Sorted(maps.Keys(c.Exporters)) {
		if !slices.Contains(signals, signal) {
			problems = append(problems, oops.Errorf("exporters: unknown signal %q (want traces, metrics or logs)", signal))
		}
		if exporter := c.Exporters[signal]; exporter != exporterOTLP && exporter != exporterNone {
			problems = append(problems, oops.Errorf("exporters.%s: unknown exporter %q (want otlp or none)", signal, exporter))
		}
	}

	if c.SampleRate < 0 || c.SampleRate > 1 {
		problems = append(problems, oops.Errorf("sample_rate must be between 0 and 1, got %v", c.SampleRate))
	}

	if c.MetricInterval <= 0 {
		problems = append(problems, oops.Errorf("metric_interval must be positive, got %s", c.MetricInterval))
	}

	if c.RuntimeInterval <= 0 {
		problems = append(problems, oops.Errorf("runtime_interval must be positive, got %s", c.RuntimeInterval))
	}

	if c.ShutdownTimeout <= 0 {
		problems = append(problems, oops.Errorf("shutdown_timeout must be positive, got %s", c.ShutdownTimeout))
	}

	return errors.Join(problems...)
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithSetupFn overrides the default OTLP SDK setup function. The function must
// install its providers and propagator process-wide (otel.SetTracerProvider and
// the like): the module provides whatever is installed through DI.
func WithSetupFn(fn func(ctx context.Context, serviceName string) (func(context.Context) error, error)) Option {
	return func(m *Config) { m.SetupFn = fn }
}

// WithTraceExporter sets a custom trace exporter, bypassing the Protocol-based selection.
func WithTraceExporter(e sdktrace.SpanExporter) Option {
	return func(m *Config) { m.TraceExporter = e }
}

// WithMetricExporter sets a custom metric exporter, bypassing the Protocol-based selection.
func WithMetricExporter(e sdkmetric.Exporter) Option {
	return func(m *Config) { m.MetricExporter = e }
}

// WithLogExporter sets a custom log exporter, bypassing the Protocol-based selection.
func WithLogExporter(e sdklog.Exporter) Option {
	return func(m *Config) { m.LogExporter = e }
}

// WithPropagators sets the text map propagators (default: TraceContext + Baggage).
func WithPropagators(propagators ...propagation.TextMapPropagator) Option {
	return func(m *Config) { m.Propagators = propagators }
}
