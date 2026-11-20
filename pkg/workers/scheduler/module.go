package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/go-co-op/gocron/v2" // verified v2.21.2
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	oteltrace "go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

// tracerName identifies this module's tracer.
const tracerName = "github.com/Vilsol/lakta/pkg/workers/scheduler"

// Module wires a [Scheduler] into DI as an AsyncModule.
type Module struct {
	config.Base[Config]

	config Config
	sched  *Scheduler
}

// NewModule creates a new worker-scheduler module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryWorkers, "scheduler", m.config.Name, &m.config)

	return m
}

// Init builds the gocron scheduler, registers every merged job, and provides
// the [Scheduler] to the injector so app modules can Register more jobs during
// their own Init (topo-sort guarantees scheduler inits first when declared a dep).
// The otel module always provides a TracerProvider (noop when disabled); the
// tracer falls back to noop when otel is absent entirely.
func (m *Module) Init(ctx context.Context, tp lakta.Optional[oteltrace.TracerProvider]) (*Scheduler, error) {
	if err := m.config.checkJobHandlers(); err != nil {
		return nil, err
	}

	loc, err := time.LoadLocation(m.config.Timezone)
	if err != nil {
		return nil, oops.Wrapf(err, "invalid scheduler timezone %q", m.config.Timezone)
	}

	cron, err := gocron.NewScheduler(gocron.WithLocation(loc)) // verified v2.21.2: WithLocation takes *time.Location
	if err != nil {
		return nil, oops.Wrapf(err, "failed to create scheduler")
	}

	var provider oteltrace.TracerProvider = nooptrace.NewTracerProvider()
	if p, ok := tp.Get(); ok {
		provider = p
	}

	m.sched = &Scheduler{
		cron:     cron,
		tracer:   provider.Tracer(tracerName),
		instance: m.Name(),
		defTZ:    m.config.Timezone,
		runCtx:   context.WithoutCancel(ctx),
		jobs:     make(map[string]gocron.Job),
		specs:    make(map[string]JobSpec),
	}

	for name, binder := range m.config.jobBinders {
		run, err := binder.Bind(ctx)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to resolve dependencies of job %q", name)
		}

		spec := m.config.CodeJobs[name]
		spec.Handler = func(ctx context.Context) error {
			_, err := run(ctx)
			return err
		}
		m.config.CodeJobs[name] = spec
	}

	for name, spec := range m.config.MergedJobs() {
		if err := m.sched.Register(name, spec); err != nil {
			return nil, oops.Wrapf(err, "failed to register job %q", name)
		}
	}

	return m.sched, nil
}

// StartAsync starts the gocron scheduler (non-blocking).
func (m *Module) StartAsync(_ context.Context) error {
	m.sched.cron.Start() // verified v2.21.2: Start() is non-blocking

	return nil
}

// Constructors returns the WithJob handlers that take DI dependencies, in job-name order.
func (m *Module) Constructors() []lakta.Constructor {
	constructors := make([]lakta.Constructor, 0, len(m.config.jobBinders))
	for _, name := range slices.Sorted(maps.Keys(m.config.jobBinders)) {
		constructors = append(constructors, m.config.jobBinders[name])
	}

	return constructors
}

// Shutdown stops gocron (blocks until in-flight jobs finish) raced against ctx,
// mirroring pool.awaitClose: on the deadline it returns a wrapped ctx error.
func (m *Module) Shutdown(ctx context.Context) error {
	if m.sched == nil {
		return nil
	}

	done := make(chan error, 1)
	go func() { done <- m.sched.cron.Shutdown() }() // verified v2.21.2: Shutdown() blocks until in-flight jobs finish

	select {
	case err := <-done:
		return oops.Wrapf(err, "failed to shut down scheduler")
	case <-ctx.Done():
		return oops.Wrapf(ctx.Err(), "timed out draining scheduler")
	}
}

// OnReload re-loads config then diffs MergedJobs against the live specs: added
// names get Registered, removed names get removed, and any name whose
// schedule/tz/jitter/overlap/enabled changed is re-Registered. Handlers are
// code-owned and persist across reload (config never carries a func).
func (m *Module) OnReload(k *koanf.Koanf) {
	ctx := m.sched.runCtx

	reloaded := m.CodeConfig()
	// The handlers Init bound from DI live in the current CodeJobs.
	reloaded.CodeJobs = m.config.CodeJobs

	if err := config.UnmarshalKoanf(&reloaded, k, m.ConfigPath()); err != nil {
		slox.Error(ctx, "failed to reload scheduler config", slog.Any("error", err))
		return
	}

	if err := errors.Join(config.Validate(&reloaded, m.ConfigPath()), reloaded.checkJobHandlers()); err != nil {
		slox.Error(ctx, "reloaded scheduler config is invalid; keeping the previous one", slog.Any("error", err))
		return
	}

	// Only jobs this module registered are its to remove; a job added at
	// runtime through Scheduler.Register is not described by config at all.
	managed := m.config.MergedJobs()

	m.config = reloaded
	desired := reloaded.MergedJobs()

	m.sched.mu.Lock()
	live := maps.Clone(m.sched.specs)
	m.sched.mu.Unlock()

	for name := range managed {
		if _, ok := desired[name]; !ok {
			if err := m.sched.remove(name); err != nil {
				slox.Error(ctx, "failed to remove job on reload", slog.String("job", name), slog.Any("error", err))
			}
		}
	}

	for name, spec := range desired {
		old, existed := live[name]
		if existed && !specChanged(old, spec) {
			continue
		}

		if err := m.sched.Register(name, spec); err != nil {
			slox.Error(ctx, "failed to (re)register job on reload", slog.String("job", name), slog.Any("error", err))
		}
	}
}

// specChanged reports whether any config-derived field of two specs differs.
// Handler is code-owned and excluded (funcs are not comparable anyway).
func specChanged(a, b JobSpec) bool {
	return a.Schedule != b.Schedule ||
		a.Timezone != b.Timezone ||
		a.Jitter != b.Jitter ||
		a.Overlap != b.Overlap ||
		a.enabled() != b.enabled()
}
