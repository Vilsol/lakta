package lakta

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Vilsol/slox"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"github.com/sourcegraph/conc/pool"
)

const DefaultShutdownTimeout = 30 * time.Second

// Runtime orchestrates module initialization, startup, and shutdown.
type Runtime struct {
	modules   []Module
	describer Describer

	ready     chan struct{}
	readyOnce sync.Once
}

// NewRuntime creates a runtime with the given modules. Init order follows what
// the modules provide and depend on; where that leaves a choice, list order wins.
func NewRuntime(modules ...Module) *Runtime {
	return &Runtime{
		modules: modules,
		ready:   make(chan struct{}),
	}
}

// Ready returns a channel that is closed once every module is initialized and
// every async module has started, just before the sync modules start serving.
// It stays open when boot fails; Run then returns the error instead.
func (r *Runtime) Ready() <-chan struct{} {
	return r.ready
}

// Run starts the runtime, handling SIGTERM/SIGINT for graceful shutdown.
func (r *Runtime) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return r.RunContext(ctx)
}

// RunContext initializes, starts, and manages graceful shutdown of all modules.
// ctx cancellation is the shutdown trigger — callers are responsible for signal handling.
func (r *Runtime) RunContext(ctx context.Context) error {
	if mode, ok := os.LookupEnv(DescribeEnv); ok {
		return r.describe(ctx, mode)
	}
	return r.run(ctx)
}

func (r *Runtime) run(ctx context.Context) error {
	// Adopt a ctx-supplied container (harness/test-slice doubles) instead of
	// replacing it.
	if !HasInjector(ctx) {
		ctx = NewContext(ctx)
	}

	// Values already in the adopted container (test doubles) satisfy required
	// dependencies no module provides.
	sorted, meta, err := sortModules(r.modules, containerOf(ctx).has)
	if err != nil {
		slox.Error(ctx, "failed resolving module order", slog.Any("error", err))
		return err
	}

	// Provided before the Init loop so later-initializing modules (the
	// actuator) can Invoke[*RuntimeInfo].
	info := &RuntimeInfo{modules: describeModules(sorted, meta)}
	ProvideValue(ctx, info)

	initialized, err := r.initModules(ctx, sorted, meta, info)
	if err != nil {
		return err
	}

	// Wire HotReloadable modules to the ReloadNotifier.
	if notifier, err := Invoke[ReloadNotifier](ctx); err == nil {
		for order, module := range initialized {
			if info.disabled(order) {
				continue
			}
			if hr, ok := module.(HotReloadable); ok {
				notifier.OnReload(hr.OnReload)
			}
			if v, ok := module.(ValidatableModule); ok {
				notifier.OnValidate(v.ValidateReload)
			}
		}

		// Registered last so it reports after the modules have applied the reload.
		if previous, err := Invoke[*koanf.Koanf](ctx); err == nil {
			notifier.OnReload(func(current *koanf.Koanf) {
				reportReload(ctx, initialized, info, previous, current)
				previous = current
			})
		}
	}

	// Inject logger into context
	logger, err := Invoke[*slog.Logger](ctx)
	if err != nil || logger == nil {
		slox.Warn(ctx, "failed to retrieve logger, continuing with default logger", slog.Any("error", err))

		logger = slog.Default()
		ProvideValue(ctx, logger)
	}

	ctx = slox.Into(ctx, logger)

	// Init durations and states are now recorded; render the wiring report.
	emitWiringReport(ctx, info)
	warnOnVersionSkew(ctx)

	// Phase 1: Start async modules (non-blocking setup).
	if err := startAsync(ctx, sorted, info); err != nil {
		slox.Error(ctx, "async modules failed", slog.Any("error", err))

		shutdownTimeout, cancel := shutdownContext(ctx)
		defer cancel()

		if shutdownErr := r.shutdown(shutdownTimeout, initialized, info); shutdownErr != nil {
			return shutdownErr
		}

		return oops.Wrapf(err, "async modules failed")
	}

	r.readyOnce.Do(func() { close(r.ready) })

	// Phase 2: Start sync modules. The first sync module to return (clean OR error)
	// records the originating cause and cancels syncCtx; siblings observe the
	// cancellation and return, then the runtime proceeds to graceful shutdown.
	syncCtx, cancelSync := context.WithCancel(ctx)
	defer cancelSync()

	var (
		firstExit sync.Once
		firstErr  error
	)

	syncPool := pool.New().
		WithErrors().
		WithContext(syncCtx).
		WithCancelOnError()

	hasSyncModules := false

	for order, module := range sorted {
		if info.disabled(order) {
			continue
		}

		if m, ok := module.(SyncModule); ok {
			hasSyncModules = true
			name := fmt.Sprintf("%T", module)

			syncPool.Go(func(ctx context.Context) error {
				info.setState(order, StateStarted)

				if cs, ok := m.(contextSetter); ok {
					cs.setCtx(ctx)
				}

				err := safeCall(func() error { return m.Start(ctx) })

				// First to return records the cause and cancels siblings; later
				// returns (often context.Canceled from this cancellation) are ignored.
				firstExit.Do(func() {
					firstErr = err
					cancelSync()
				})

				if err != nil {
					slox.Error(ctx, "failed starting sync module",
						slog.String("name", name), slog.Any("error", err))

					return oops.With("name", name).Wrapf(err, "failed starting module")
				}

				return nil
			})
		}
	}

	if hasSyncModules {
		syncDone := make(chan struct{})
		go func() {
			_ = syncPool.Wait()
			close(syncDone)
		}()

		select {
		case <-ctx.Done():
			slox.Info(ctx, "shutdown signal received")

			// Sync modules see the same cancellation; let their Start return
			// (e.g. a worker finishing in-flight tasks) before any Shutdown runs,
			// within the one shutdown deadline.
			stopCtx, cancel := shutdownContext(ctx)
			defer cancel()

			select {
			case <-syncDone:
			case <-stopCtx.Done():
				slox.Warn(ctx, "sync modules did not return before the shutdown deadline")
			}

			return r.shutdown(stopCtx, initialized, info)
		case <-syncDone:
			// A sync module returned, so we are shutting down regardless. Surface the
			// originating cause only if it was a genuine failure — not a clean exit
			// and not a parent-context cancellation (SIGTERM).
			if firstErr != nil && ctx.Err() == nil {
				slox.Error(ctx, "sync module failed", slog.Any("error", firstErr))

				shutdownTimeout, cancel := shutdownContext(ctx)
				defer cancel()

				if shutdownErr := r.shutdown(shutdownTimeout, initialized, info); shutdownErr != nil {
					return shutdownErr
				}

				return oops.Wrapf(firstErr, "sync module failed")
			}

			slox.Info(ctx, "a sync module stopped, shutting down")
		}
	} else {
		<-ctx.Done()
		slox.Info(ctx, "shutdown signal received")
	}

	shutdownTimeout, cancel := shutdownContext(ctx)
	defer cancel()

	return r.shutdown(shutdownTimeout, initialized, info)
}

// startAsync runs every async module's StartAsync concurrently and waits for
// all of them.
func startAsync(ctx context.Context, sorted []Module, info *RuntimeInfo) error {
	asyncPool := pool.New().
		WithErrors().
		WithContext(ctx).
		WithCancelOnError()

	for order, module := range sorted {
		if info.disabled(order) {
			continue
		}

		name := fmt.Sprintf("%T", module)

		switch m := module.(type) {
		case AsyncModule:
			asyncPool.Go(func(ctx context.Context) error {
				info.setState(order, StateStarted)

				if err := safeCall(func() error { return m.StartAsync(ctx) }); err != nil {
					slox.Error(ctx, "failed starting async module",
						slog.String("name", name), slog.Any("error", err))

					return oops.With("name", name).Wrapf(err, "failed starting module")
				}

				return nil
			})
		case SyncModule:
			// handled in phase 2
		default:
			slox.Debug(ctx, "skipping starting module without any start function",
				slog.String("name", name))
		}
	}

	return asyncPool.Wait() //nolint:wrapcheck // each module's error is already wrapped with its name
}

// initModules initializes modules sequentially in dependency order, loading
// and validating config for Configurable modules first and recording
// state/duration in info. A config problem does not stop the pass: the
// remaining modules still have their config loaded and checked (but are not
// initialized), so every config problem is reported at once. On failure it
// tears down the already-initialized prefix and returns the wrapped error.
func (r *Runtime) initModules(ctx context.Context, sorted []Module, meta []moduleMeta, info *RuntimeInfo) ([]Module, error) {
	initialized := make([]Module, 0, len(sorted))

	var configErrs []error

	for order, module := range sorted {
		name := fmt.Sprintf("%T", module)

		if err := loadConfig(ctx, module); err != nil {
			slox.Error(ctx, "invalid config for module", slog.String("name", name), slog.Any("error", err))
			info.setState(order, StateFailed)
			configErrs = append(configErrs, oops.With("name", name).Wrapf(err, "invalid config for module %s", name))

			continue
		}

		// Once any config is known bad nothing more is initialized; the loop
		// only keeps collecting config problems.
		if len(configErrs) > 0 {
			continue
		}

		if d, ok := module.(Disableable); ok && !d.Enabled() {
			slox.Debug(ctx, "module is disabled, skipping", slog.String("name", name))
			info.setState(order, StateDisabled)
			// Kept in the slice so an index stays the module's init order.
			initialized = append(initialized, module)

			continue
		}

		if err := checkRequired(ctx, sorted, meta, info, order); err != nil {
			slox.Error(ctx, "module dependency was not provided", slog.String("name", name), slog.Any("error", err))
			info.setState(order, StateFailed)
			r.teardown(ctx, initialized, info)

			return nil, err
		}

		initStart := time.Now()
		if err := safeCall(func() error { return runInit(ctx, module, meta[order].init) }); err != nil {
			slox.Error(ctx, "failed initializing module", slog.String("name", name), slog.Any("error", err))
			info.setState(order, StateFailed)
			r.teardown(ctx, initialized, info)

			return nil, oops.
				With("name", name).
				Wrapf(err, "failed initializing module %s", name)
		}

		info.setInitDuration(order, time.Since(initStart))
		info.setState(order, StateInitialized)

		initialized = append(initialized, module)
	}

	if len(configErrs) > 0 {
		r.teardown(ctx, initialized, info)
		return nil, oops.Wrapf(errors.Join(configErrs...), "invalid configuration")
	}

	if err := checkUnclaimedConfig(ctx, sorted); err != nil {
		r.teardown(ctx, initialized, info)
		return nil, err
	}

	return initialized, nil
}

// reportReload logs, per module, which changed config keys the module applied
// and which need a restart, so a changed value never silently does nothing.
func reportReload(ctx context.Context, modules []Module, info *RuntimeInfo, previous, current *koanf.Koanf) {
	for order, module := range modules {
		reporter, ok := module.(ConfigChangeReporter)
		if !ok || info.disabled(order) {
			continue
		}

		_, reloads := module.(HotReloadable)

		var applied, restart []string
		for _, change := range reporter.ConfigChanges(previous, current) {
			if reloads && change.Reloadable {
				applied = append(applied, change.Key)
			} else {
				restart = append(restart, change.Key)
			}
		}

		name := fmt.Sprintf("%T", module)

		if len(applied) > 0 {
			slox.Info(ctx, "config reloaded", slog.String("name", name), slog.Any("applied", applied))
		}
		if len(restart) > 0 {
			slox.Warn(ctx, "config changed but takes effect only after a restart", slog.String("name", name), slog.Any("keys", restart))
		}
	}
}

// loadConfig loads and validates one module's config. A disabled module is not
// validated: its settings are not in use.
func loadConfig(ctx context.Context, module Module) error {
	if c, ok := module.(Configurable); ok {
		if k, err := Invoke[*koanf.Koanf](ctx); err == nil && k.Exists(c.ConfigPath()) {
			if err := c.LoadConfig(k); err != nil {
				return err //nolint:wrapcheck // the caller names the module
			}
		}
	}

	if d, ok := module.(Disableable); ok && !d.Enabled() {
		return nil
	}

	if v, ok := module.(ConfigValidator); ok {
		return v.ValidateConfig() //nolint:wrapcheck // the caller names the module
	}

	return nil
}

// checkUnclaimedConfig looks for config sections that sit next to a module's
// section but belong to no module in this runtime: another service's block in
// a shared file, or a mistyped category, type or instance name. They are
// logged, or returned as an error under StrictConfig.
func checkUnclaimedConfig(ctx context.Context, sorted []Module) error {
	k, err := Invoke[*koanf.Koanf](ctx)
	if err != nil {
		return nil //nolint:nilerr // no config module, nothing to check
	}

	claimed := make(map[string]bool)
	prefixes := make(map[string]bool)

	for _, m := range sorted {
		c, ok := m.(Configurable)
		if !ok || c.ConfigPath() == "" {
			continue
		}

		claimed[c.ConfigPath()] = true

		segments := strings.Split(c.ConfigPath(), ".")
		for i := 1; i < len(segments); i++ {
			prefixes[strings.Join(segments[:i], ".")] = true
		}
	}

	var unclaimed []string

	var walk func(path string)
	walk = func(path string) {
		children, _ := k.Get(path).(map[string]any)

		var siblings []string
		for child := range children {
			if full := path + "." + child; claimed[full] || prefixes[full] {
				siblings = append(siblings, child)
			}
		}
		slices.Sort(siblings)

		for _, child := range slices.Sorted(maps.Keys(children)) {
			full := path + "." + child

			switch {
			case claimed[full]:
			case prefixes[full]:
				walk(full)
			default:
				unclaimed = append(unclaimed, fmt.Sprintf("%s (this service reads: %s)", full, strings.Join(siblings, ", ")))
			}
		}
	}

	for root := range prefixes {
		if !strings.Contains(root, ".") {
			walk(root)
		}
	}

	if len(unclaimed) == 0 {
		return nil
	}

	slices.Sort(unclaimed)

	if strict, _ := Invoke[StrictConfig](ctx); bool(strict) {
		return oops.With("sections", unclaimed).Errorf("config sections no module reads: %s", strings.Join(unclaimed, "; "))
	}

	slox.Warn(ctx, "config sections no module in this service reads; check for a mistyped category, type or instance name",
		slog.Any("sections", unclaimed))

	return nil
}

// shutdownContext derives a fresh timeout context for shutdown. It preserves
// ctx values (logger, injector) but is detached from ctx cancellation, which is
// typically already triggered by the time shutdown runs.
func shutdownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), DefaultShutdownTimeout)
}

// safeCall runs fn, converting any panic into an error with a stack trace.
func safeCall(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = oops.With("stack", string(debug.Stack())).Errorf("panic: %v", r)
		}
	}()
	return fn()
}

// shutdownModule runs module.Shutdown in a goroutine and races it against ctx.
// On deadline expiry the goroutine is abandoned (the process is exiting) and a
// timeout error is returned. Panics inside Shutdown are recovered into an error.
func shutdownModule(ctx context.Context, module Module) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- oops.With("stack", string(debug.Stack())).Errorf("panic during shutdown: %v", r)
			}
		}()
		done <- module.Shutdown(ctx)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return oops.Wrapf(ctx.Err(), "shutdown deadline exceeded")
	}
}

// teardown shuts down modules in reverse order under a fresh deadline, logging
// but not returning errors. Used when cleaning up after an Init failure.
func (r *Runtime) teardown(ctx context.Context, initialized []Module, info *RuntimeInfo) {
	timeoutCtx, cancel := shutdownContext(ctx)
	defer cancel()

	for order, module := range slices.Backward(initialized) {
		if info.disabled(order) {
			continue
		}

		name := fmt.Sprintf("%T", module)

		if timeoutCtx.Err() != nil {
			slox.Error(ctx, "shutdown deadline exceeded, skipping module teardown", slog.String("name", name))
			continue
		}

		if err := shutdownModule(timeoutCtx, module); err != nil {
			slox.Error(ctx, "failed shutting down module", slog.String("name", name), slog.Any("error", err))
			continue
		}

		info.setState(order, StateStopped)
	}
}

// shutdown shuts down modules in reverse order, returning the first error.
// Modules remaining after the deadline expires are logged and skipped.
// initialized is a prefix of the topo-sorted slice, so its index is the
// module's InitOrder.
func (r *Runtime) shutdown(ctx context.Context, initialized []Module, info *RuntimeInfo) error {
	var firstErr error

	for order, module := range slices.Backward(initialized) {
		if info.disabled(order) {
			continue
		}

		name := fmt.Sprintf("%T", module)

		if ctx.Err() != nil {
			slox.Error(ctx, "shutdown deadline exceeded, skipping module", slog.String("name", name))
			if firstErr == nil {
				firstErr = oops.With("name", name).Wrapf(ctx.Err(), "shutdown deadline exceeded")
			}
			continue
		}

		if err := shutdownModule(ctx, module); err != nil {
			slox.Error(ctx, "failed shutting down module", slog.String("name", name), slog.Any("error", err))
			if firstErr == nil {
				firstErr = oops.With("name", name).Wrapf(err, "failed shutting down module")
			}
			continue
		}

		info.setState(order, StateStopped)
	}

	return firstErr
}

// ErrUnmetDependency is the typed sentinel for a module declaring a required
// dependency no other module Provides(). Unmet-dep errors wrap it (oops, with
// module/type detail) so callers match via errors.Is instead of string-matching.
var ErrUnmetDependency = errors.New("unmet module dependency")

// Validate runs the dependency topo-sort only — no container, no Init, no side
// effects. Catches cycles and unmet declared required deps up front.
// Limitation: undeclared lakta.Invoke calls are invisible here and only
// surface at Init.
func (r *Runtime) Validate() error {
	_, _, err := sortModules(r.modules, nil)
	return err
}

// describeModules builds the initial []ModuleInfo (State = StatePending) from
// the sorted modules and their meta, assigning InitOrder = index.
func describeModules(sorted []Module, meta []moduleMeta) []ModuleInfo {
	infos := make([]ModuleInfo, len(sorted))

	for i, m := range sorted {
		var name string
		if nm, ok := m.(NamedModule); ok {
			name = nm.Name()
		}

		infos[i] = ModuleInfo{
			Name:      name,
			Type:      fmt.Sprintf("%T", m),
			InitOrder: i,
			Provides:  renderTypes(meta[i].provides),
			Requires:  renderTypes(meta[i].required),
			Optional:  renderTypes(meta[i].optional),
			Lifecycle: lifecycleOf(m),
			State:     StatePending,
		}
	}

	return infos
}
