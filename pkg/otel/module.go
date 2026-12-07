package otel

import (
	"context"
	"log/slog"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	nooplog "go.opentelemetry.io/otel/log/noop"
	otelmetric "go.opentelemetry.io/otel/metric"
	noopmetric "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

// Module manages OpenTelemetry SDK lifecycle.
type Module struct {
	config.Base[Config]

	config    Config
	providers otelProviders
}

// NewModule creates a new OTEL module
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryOTel, "otel", m.config.Name, &m.config)

	return m
}

// Config returns the current module configuration.
func (m *Module) Config() Config {
	return m.config
}

// Init sets up the entire OTEL provider and exporter stack. Every result is
// always provided: a signal that is off, disabled or failed open gets a noop
// provider, and the registry exists so a management server can mount /metrics
// regardless of how (or whether) the SDK came up.
//
// What is provided is what the modules report to: they take their providers
// and the propagator from DI before the process-wide ones, so DI must hold
// the real ones in every configuration, a custom setup function included.
//
//nolint:ireturn // the OTel provider interfaces are the types dependents ask for
func (m *Module) Init(ctx context.Context) (
	oteltrace.TracerProvider, otelmetric.MeterProvider, otellog.LoggerProvider, propagation.TextMapPropagator, *prometheus.Registry, error,
) {
	if err := m.claimGlobals(ctx); err != nil {
		return nil, nil, nil, nil, nil, err
	}

	if err := m.setup(ctx); err != nil {
		return nil, nil, nil, nil, nil, err
	}

	if m.providers.registry == nil {
		m.providers.registry = prometheus.NewRegistry()
	}

	m.warnDefaultServiceName(ctx)

	// A setup function can only install what it built process-wide.
	if m.providers.fromGlobals {
		return otel.GetTracerProvider(), otel.GetMeterProvider(), global.GetLoggerProvider(), otel.GetTextMapPropagator(), m.providers.registry, nil
	}

	var (
		tracerProvider oteltrace.TracerProvider = nooptrace.NewTracerProvider()
		meterProvider  otelmetric.MeterProvider = noopmetric.NewMeterProvider()
		loggerProvider otellog.LoggerProvider   = nooplog.NewLoggerProvider()
	)

	if m.providers.tracerProvider != nil {
		tracerProvider = m.providers.tracerProvider
	}
	if m.providers.meterProvider != nil {
		meterProvider = m.providers.meterProvider
	}
	if m.providers.loggerProvider != nil {
		loggerProvider = m.providers.loggerProvider
	}

	return tracerProvider, meterProvider, loggerProvider, m.config.propagator(), m.providers.registry, nil
}

// warnDefaultServiceName says once that the service has no name of its own.
// Every backend groups telemetry by service name, so a fleet left at the
// default shows up as one service.
func (m *Module) warnDefaultServiceName(ctx context.Context) {
	if !m.providers.exports || m.config.ServiceName != defaultServiceName {
		return
	}

	slox.Warn(ctx, "telemetry is exported under the default service name, which every service left at the default shares: set service_name",
		slog.String("service_name", defaultServiceName),
		slog.String("config", m.ConfigPath()+".service_name"),
	)
}

// globalClaim is registered in DI by the instance that owns the process-wide
// OTel state. It stays undeclared and unexported: nothing may depend on it, it
// only lets a second claimant find the first.
type globalClaim struct{}

// claimGlobals fails when another instance already owns the OTel globals,
// which the later Init would otherwise silently replace.
func (m *Module) claimGlobals(ctx context.Context) error {
	if !m.config.Global || !lakta.HasInjector(ctx) {
		return nil
	}

	claims, err := lakta.Invoke[lakta.Instances[globalClaim]](ctx)
	if err != nil {
		return oops.Wrapf(err, "failed to look up the owner of the OpenTelemetry globals")
	}

	if owners := claims.Names(); len(owners) > 0 {
		return oops.
			With("instance", m.Name()).
			With("claimed_by", owners[0]).
			Errorf(
				"otel instances %q and %q both claim the process-wide OpenTelemetry globals: set `global: false` on one of them",
				owners[0], m.Name(),
			)
	}

	lakta.ProvideValue(ctx, globalClaim{})

	return nil
}

// setup fills m.providers; whatever it leaves nil is provided as a noop.
func (m *Module) setup(ctx context.Context) error {
	if !m.config.Enabled {
		m.providers.shutdown = func(context.Context) error { return nil }
		return nil
	}

	if m.config.SetupFn != nil {
		shutdown, err := m.config.SetupFn(ctx, m.config.ServiceName)
		if err != nil {
			return m.handleSetupError(ctx, err)
		}
		m.providers = otelProviders{shutdown: shutdown, fromGlobals: true, exports: true}

		return nil
	}

	var err error
	m.providers, err = setupOTelSDK(ctx, m.config)
	if err != nil {
		return m.handleSetupError(ctx, err)
	}

	return nil
}

// handleSetupError applies the fail-open policy: fatal when Required, otherwise
// log a warning, fall back to noop providers, and continue.
func (m *Module) handleSetupError(ctx context.Context, err error) error {
	if m.config.Required {
		return oops.Wrapf(err, "failed to setup OpenTelemetry SDK")
	}

	slox.Warn(ctx, "OpenTelemetry setup failed, continuing without telemetry",
		slog.String("module", m.config.Name), slog.Any("error", err))

	m.providers = otelProviders{shutdown: func(context.Context) error { return nil }}

	// Reset the OTel globals to noop too: instrumentation an application adds
	// itself reads them, and the setup may have set them before failing.
	if m.config.Global {
		otel.SetTracerProvider(nooptrace.NewTracerProvider())
		otel.SetMeterProvider(noopmetric.NewMeterProvider())
		global.SetLoggerProvider(nooplog.NewLoggerProvider())
	}

	return nil
}

// Shutdown gracefully stops the OTEL exporters.
func (m *Module) Shutdown(ctx context.Context) error {
	flushCtx, cancel := context.WithTimeout(ctx, m.config.ShutdownTimeout)
	defer cancel()

	err := m.providers.shutdown(flushCtx)
	if err == nil || m.config.Required {
		return err
	}

	// The service itself stopped cleanly, and telemetry a collector did not
	// take is lost whichever way the process exits.
	slox.Warn(ctx, "failed to flush telemetry on shutdown", slog.Any("error", err))

	return nil
}
