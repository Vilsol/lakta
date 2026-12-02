package scheduler_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/lakta/pkg/workers/scheduler"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

// tally stands in for an app dependency a job works with.
type tally struct {
	runs atomic.Int64
}

func newTally() *tally { return &tally{} }

func initScheduler(t *testing.T, h *testkit.Harness, m *scheduler.Module) *scheduler.Scheduler {
	t.Helper()
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNoError(t, m.StartAsync(h.Ctx()))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	sched, err := lakta.Invoke[*scheduler.Scheduler](h.Ctx())
	testza.AssertNoError(t, err)

	return sched
}

func TestWithJob_HandlerReceivesDependencies(t *testing.T) {
	t.Parallel()

	tl := newTally()
	h := testkit.WithValue(testkit.NewHarness(t), tl)

	var sawCtx atomic.Bool
	m := scheduler.NewModule(
		scheduler.WithJob("with_ctx", everyHour, func(ctx context.Context, dep *tally) error {
			sawCtx.Store(ctx != nil)
			dep.runs.Add(1)
			return nil
		}),
		scheduler.WithJob("no_ctx", everyHour, func(dep *tally) error {
			dep.runs.Add(1)
			return nil
		}),
	)

	testza.AssertNoError(t, lakta.NewRuntime(m, lakta.Provide(newTally)).Validate())

	sched := initScheduler(t, h, m)
	testza.AssertNoError(t, sched.RunNow("with_ctx"))
	testza.AssertNoError(t, sched.RunNow("no_ctx"))

	waitUntil(t, func() bool { return tl.runs.Load() == 2 }, "both jobs to run")
	testza.AssertTrue(t, sawCtx.Load())
}

func TestWithJob_UnresolvedDependencyFailsInit(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := scheduler.NewModule(scheduler.WithJob("j", everyHour, func(*tally) error { return nil }))

	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), `"j"`)
}

func TestWithJob_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := scheduler.NewModule(scheduler.WithJob("j", everyHour, func(context.Context, *tally) error { return nil }))

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "tally")
}

func TestWithJob_LegacySignatureNeedsNothingFromDI(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	m := scheduler.NewModule(scheduler.WithJob("j", everyHour, func(context.Context) error {
		close(done)
		return nil
	}))

	// Only the pipeline's built-ins are left, and none of them needs anything.
	for _, constructor := range m.Constructors() {
		testza.AssertEqual(t, 0, len(constructor.Dependencies()), constructor.Name())
	}
	testza.AssertNoError(t, lakta.NewRuntime(m).Validate())

	testza.AssertNoError(t, initScheduler(t, testkit.NewHarness(t), m).RunNow("j"))
	waitFor(t, done)
}

func TestWithJob_ReloadKeepsBoundHandler(t *testing.T) {
	t.Parallel()

	tl := newTally()
	h := testkit.WithValue(testkit.NewHarness(t), tl)
	m := scheduler.NewModule(scheduler.WithJob("j", everyHour, func(dep *tally) error {
		dep.runs.Add(1)
		return nil
	}))

	sched := initScheduler(t, h, m)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{prefix + "j.schedule": "@every 2h"}, "."), nil))
	m.OnReload(k)

	testza.AssertEqual(t, "@every 2h", sched.Jobs()[0].Schedule)
	testza.AssertNoError(t, sched.RunNow("j"))
	waitUntil(t, func() bool { return tl.runs.Load() == 1 }, "the reloaded job to run")
}

func TestWithJob_RejectsNonHandlers(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { scheduler.WithJob("j", everyHour, "not a function") })
	testza.AssertPanics(t, func() { scheduler.WithJob("j", everyHour, nil) })
	testza.AssertPanics(t, func() { scheduler.WithJob("j", everyHour, func(*tally) {}) })
}
