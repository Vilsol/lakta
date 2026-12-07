package temporal

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/worker"
)

const (
	defaultHealthInterval = 10 * time.Second
	defaultBackoff        = time.Second
	maxBackoff            = 30 * time.Second
	healthCheckTimeout    = 5 * time.Second

	// tracerName is the name the Temporal interceptor uses for its own default tracer.
	tracerName = "temporal-sdk-go"
)

// stopper is the part of worker.Worker the run loop needs after a successful start.
type stopper interface{ Stop() }

// Module runs a Temporal worker without needing Temporal at boot: Init builds
// a lazy client (no dial) and validates the registrars; Start keeps trying to
// start the worker with backoff. The module is ready only once the worker has
// started and while periodic health checks pass; it exports
// temporal_worker_connected and temporal_dial_failures (a counter, so
// temporal_dial_failures_total in Prometheus).
type Module struct {
	config.Base[Config]

	config Config
	client client.Client

	// workerInterceptors is built once at Init so the probe and every worker
	// started later get the same list.
	workerInterceptors []interceptor.WorkerInterceptor

	// startWorker starts a worker; onFatal is called if Temporal stops it on its
	// own later (e.g. the namespace was deleted).
	startWorker func(ctx context.Context, onFatal func(error)) (stopper, error)
	checkHealth func(ctx context.Context) error

	started  atomic.Bool
	running  atomic.Bool
	healthy  atomic.Bool
	failures atomic.Int64
	stopped  chan struct{}

	dialFailures otelmetric.Int64Counter
	// metricAttrs tells instances apart on the otherwise identical metrics.
	metricAttrs otelmetric.MeasurementOption
}

// NewModule creates a new Temporal module.
func NewModule(options ...Option) *Module {
	m := &Module{
		config:  NewConfig(options...),
		stopped: make(chan struct{}),
	}
	m.Base = config.NewBase(config.CategoryWorkflows, "temporal", m.config.Name, &m.config)
	m.startWorker = m.defaultStartWorker
	m.checkHealth = m.defaultCheckHealth
	return m
}

// Provides declares the client, which Init registers itself instead of
// returning: it has to be in DI before the registrars run.
func (m *Module) Provides() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[client.Client](),
	}
}

// Constructors returns the registrars, the activity pipeline entries and the
// native interceptors, whose dependencies the module needs.
func (m *Module) Constructors() []lakta.Constructor {
	return slices.Concat(m.config.Registrars, m.config.Slots.Constructors(), m.config.ClientInterceptors, m.config.WorkerInterceptors)
}

// Init builds the lazy client and checks that the registrars succeed on a
// throwaway worker. It never contacts Temporal. Logging, telemetry and the
// health container are used when present, each falling back to its global.
func (m *Module) Init(
	ctx context.Context,
	logger lakta.Optional[*slog.Logger],
	tp lakta.Optional[oteltrace.TracerProvider],
	mp lakta.Optional[otelmetric.MeterProvider],
	h lakta.Optional[*health.Health],
) error {
	tracing, err := opentelemetry.NewTracingInterceptor(m.tracerOptions(tp))
	if err != nil {
		return oops.Wrapf(err, "failed to create tracing interceptor")
	}

	// Tracing is given to the client only: the SDK installs a client interceptor
	// that is also a worker interceptor on every worker of that client, ahead of
	// the worker's own, and would run it twice if it were in both lists.
	clientInterceptors, err := buildInterceptors(ctx, []interceptor.ClientInterceptor{tracing}, m.config.ClientInterceptors)
	if err != nil {
		return err
	}

	clientLogger := slox.From(ctx)
	if l, ok := logger.Get(); ok {
		clientLogger = l
	}

	m.client, err = client.NewLazyClient(m.config.ClientOptions(clientLogger, clientInterceptors))
	if err != nil {
		return oops.Wrapf(err, "failed to create Temporal client")
	}

	// Registered before the probe so a registrar may itself take the client,
	// and even when disabled so dependents still start: the lazy client only
	// connects on first use.
	lakta.ProvideValue[client.Client](ctx, m.client)

	if !m.config.Enabled {
		return nil
	}

	if err := m.buildWorkerInterceptors(ctx); err != nil {
		m.client.Close()
		return err
	}

	probe := worker.New(m.client, m.config.TaskQueue, m.config.WorkerOptions(ctx, m.workerInterceptors))
	for _, registrar := range m.config.Registrars {
		if _, err := registrar.Call(ctx, probe); err != nil {
			m.client.Close()
			return oops.Wrapf(err, "failed to register workflows and activities")
		}
	}

	if err := m.registerTelemetry(mp, h); err != nil {
		m.client.Close()
		return err
	}

	return nil
}

// tracerOptions leaves naming and starting spans to the SDK's tracing
// interceptor and adds the module instance to each span it starts. Without a
// provider in DI the interceptor uses the process-wide one.
func (m *Module) tracerOptions(tp lakta.Optional[oteltrace.TracerProvider]) opentelemetry.TracerOptions {
	instance := oteltrace.WithAttributes(attribute.String(lakta.InstanceAttribute, m.Name()))
	options := opentelemetry.TracerOptions{
		//nolint:spancheck // the interceptor ends the span it asked for
		SpanStarter: func(ctx context.Context, t oteltrace.Tracer, name string, opts ...oteltrace.SpanStartOption) oteltrace.Span {
			_, span := t.Start(ctx, name, append(opts, instance)...)
			return span
		},
	}
	if provider, ok := tp.Get(); ok {
		options.Tracer = provider.Tracer(tracerName)
	}

	return options
}

// buildWorkerInterceptors puts the activity pipeline first, so the native
// interceptors run inside it.
func (m *Module) buildWorkerInterceptors(ctx context.Context) error {
	runner, err := lakta.BuildTaskRunner(ctx, m.config.Slots)
	if err != nil {
		return oops.Wrapf(err, "failed to build activity pipeline")
	}

	pipeline := &activityPipeline{runner: runner, instance: m.Name()}
	m.workerInterceptors, err = buildInterceptors(ctx, []interceptor.WorkerInterceptor{pipeline}, m.config.WorkerInterceptors)

	return err
}

// buildInterceptors appends what the constructors return to the built-in
// interceptors; a constructor returning nil adds nothing.
func buildInterceptors[T any](ctx context.Context, interceptors []T, constructors []lakta.Constructor) ([]T, error) {
	for _, constructor := range constructors {
		values, err := constructor.Call(ctx)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to construct temporal interceptor")
		}

		if len(values) == 0 {
			continue
		}
		if built, ok := lakta.As[T](values[0]); ok {
			interceptors = append(interceptors, built)
		}
	}

	return interceptors, nil
}

func (m *Module) registerTelemetry(mp lakta.Optional[otelmetric.MeterProvider], h lakta.Optional[*health.Health]) error {
	provider := otel.GetMeterProvider()
	if p, ok := mp.Get(); ok {
		provider = p
	}
	meter := provider.Meter("github.com/Vilsol/lakta/pkg/workflows/temporal")
	m.metricAttrs = otelmetric.WithAttributes(attribute.String(lakta.InstanceAttribute, m.Name()))

	var err error
	m.dialFailures, err = meter.Int64Counter("temporal_dial_failures",
		otelmetric.WithDescription("Failed attempts to start the Temporal worker."))
	if err != nil {
		return oops.Wrapf(err, "failed to create dial failure counter")
	}

	connected, err := meter.Int64ObservableGauge("temporal_worker_connected",
		otelmetric.WithDescription("1 while the Temporal worker runs and Temporal answers health checks."))
	if err != nil {
		return oops.Wrapf(err, "failed to create worker gauge")
	}

	// Registered on the meter, not at creation: the SDK drops creation-time
	// callbacks for an instrument a previous instance already created.
	_, err = meter.RegisterCallback(func(ctx context.Context, o otelmetric.Observer) error {
		if m.Ready(ctx) == nil {
			o.ObserveInt64(connected, 1, m.metricAttrs)
		} else {
			o.ObserveInt64(connected, 0, m.metricAttrs)
		}
		return nil
	}, connected)
	if err != nil {
		return oops.Wrapf(err, "failed to register worker gauge callback")
	}

	if checks, ok := h.Get(); ok {
		if rerr := checks.Register(health.Config{Name: "temporal-" + m.Name(), Check: m.Ready}); rerr != nil {
			return oops.Wrapf(rerr, "failed to register readiness check")
		}
	}

	return nil
}

// Ready fails until the worker has started and whenever Temporal stops
// answering health checks.
func (m *Module) Ready(_ context.Context) error {
	if !m.running.Load() {
		return oops.Errorf("temporal worker is not running")
	}
	if !m.healthy.Load() {
		return oops.Errorf("temporal is not answering health checks")
	}
	return nil
}

// Start keeps trying to start the worker until it runs, then blocks until ctx
// is done and stops the worker. When disabled it only waits for ctx.
func (m *Module) Start(ctx context.Context) error {
	m.started.Store(true)
	defer close(m.stopped)

	if !m.config.Enabled {
		<-ctx.Done()
		return nil
	}

	go m.healthLoop(ctx)

	backoff := m.config.backoff
	for {
		fatal := make(chan error, 1)
		w, err := m.startWorker(ctx, func(err error) {
			select {
			case fatal <- err:
			default:
			}
		})
		if err == nil {
			m.running.Store(true)
			select {
			case <-ctx.Done():
				m.running.Store(false)
				w.Stop()
				return nil
			case err = <-fatal:
				// Temporal stopped the worker; report NotReady and start a new one.
				m.running.Store(false)
				w.Stop()
				err = oops.Wrapf(err, "temporal worker stopped")
			}
		}

		m.failures.Add(1)
		if m.dialFailures != nil {
			m.dialFailures.Add(ctx, 1, m.metricAttrs)
		}
		slox.Warn(ctx, "temporal worker failed to start, retrying",
			slog.Any("error", err), slog.Duration("retry_in", backoff))

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff) //nolint:mnd // exponential backoff
	}
}

func (m *Module) healthLoop(ctx context.Context) {
	for {
		checkCtx, cancel := context.WithTimeout(ctx, healthCheckTimeout)
		m.healthy.Store(m.checkHealth(checkCtx) == nil)
		cancel()

		select {
		case <-ctx.Done():
			return
		case <-time.After(m.config.healthInterval):
		}
	}
}

func (m *Module) defaultStartWorker(ctx context.Context, onFatal func(error)) (stopper, error) { //nolint:ireturn // narrow internal interface
	opts := m.config.WorkerOptions(ctx, m.workerInterceptors)
	opts.OnFatalError = onFatal
	w := worker.New(m.client, m.config.TaskQueue, opts)
	for _, registrar := range m.config.Registrars {
		if _, err := registrar.Call(ctx, w); err != nil {
			return nil, oops.Wrapf(err, "failed to register workflows and activities")
		}
	}
	if err := w.Start(); err != nil {
		return nil, oops.Wrapf(err, "failed to start worker")
	}
	return w, nil
}

func (m *Module) defaultCheckHealth(ctx context.Context) error {
	_, err := m.client.CheckHealth(ctx, &client.CheckHealthRequest{})
	return oops.Wrapf(err, "temporal health check failed")
}

// Shutdown waits for Start to stop the worker, then closes the client.
func (m *Module) Shutdown(ctx context.Context) error {
	if m.started.Load() {
		select {
		case <-m.stopped:
		case <-ctx.Done():
			return oops.Wrapf(ctx.Err(), "temporal worker did not stop in time")
		}
	}
	if m.client != nil {
		m.client.Close()
	}
	return nil
}
