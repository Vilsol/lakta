package temporal

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/hellofresh/health-go/v5"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

var (
	_ lakta.SyncModule        = (*Module)(nil)
	_ lakta.Configurable      = (*Module)(nil)
	_ lakta.NamedModule       = (*Module)(nil)
	_ lakta.Provider          = (*Module)(nil)
	_ lakta.ConstructorHolder = (*Module)(nil)
)

type fakeWorker struct{ stopped atomic.Bool }

func (f *fakeWorker) Stop() { f.stopped.Store(true) }

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met within 5s")
}

func TestModule_Provides_ClientType(t *testing.T) {
	t.Parallel()
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[client.Client]()}, NewModule().Provides())
}

func TestInit_DoesNotDial(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithTarget("127.0.0.1:1"), WithTaskQueue("q"))

	start := time.Now()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertTrue(t, time.Since(start) < time.Second)
	testza.AssertNotNil(t, m.client)
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestInit_RegistrarErrorFails(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithTarget("127.0.0.1:1"), WithTaskQueue("q"), WithRegistrar(func(context.Context, worker.Worker) error {
		return errors.New("bad registration")
	}))
	testza.AssertNotNil(t, lakta.InitModule(h.Ctx(), m))
}

func TestStart_RetriesUntilWorkerStartsThenReadyFollowsHealth(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithTarget("127.0.0.1:1"), WithTaskQueue("q"), withHealthInterval(20*time.Millisecond), withBackoff(10*time.Millisecond))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	var attempts atomic.Int32
	var healthy atomic.Bool
	healthy.Store(true)
	w := &fakeWorker{}
	m.startWorker = func(context.Context, func(error)) (stopper, error) {
		if attempts.Add(1) < 3 {
			return nil, errors.New("temporal unreachable")
		}
		return w, nil
	}
	m.checkHealth = func(context.Context) error {
		if healthy.Load() {
			return nil
		}
		return errors.New("unhealthy")
	}

	ctx, cancel := context.WithCancel(h.Ctx())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()

	testza.AssertNotNil(t, m.Ready(ctx))
	eventually(t, func() bool { return m.Ready(ctx) == nil })
	testza.AssertEqual(t, int64(2), m.failures.Load())

	healthy.Store(false)
	eventually(t, func() bool { return m.Ready(ctx) != nil })
	healthy.Store(true)
	eventually(t, func() bool { return m.Ready(ctx) == nil })

	cancel()
	testza.AssertNil(t, <-done)
	testza.AssertTrue(t, w.stopped.Load())
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestStart_DisabledBlocksUntilCancelled(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithEnabled(false))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	ctx, cancel := context.WithCancel(h.Ctx())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()

	select {
	case <-done:
		t.Fatal("disabled Start returned before cancellation")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	testza.AssertNil(t, <-done)
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestShutdown_WithoutStartDoesNotHang(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithTarget("127.0.0.1:1"), WithTaskQueue("q"))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	start := time.Now()
	testza.AssertNil(t, m.Shutdown(context.Background()))
	testza.AssertTrue(t, time.Since(start) < time.Second)
}

func TestStart_FatalWorkerErrorMakesNotReadyAndRestarts(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithTarget("127.0.0.1:1"), WithTaskQueue("q"), withHealthInterval(20*time.Millisecond), withBackoff(10*time.Millisecond))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	var attempts atomic.Int32
	fatal := make(chan func(error), 2)
	workers := make(chan *fakeWorker, 2)
	m.startWorker = func(_ context.Context, onFatal func(error)) (stopper, error) {
		attempts.Add(1)
		w := &fakeWorker{}
		fatal <- onFatal
		workers <- w
		return w, nil
	}
	m.checkHealth = func(context.Context) error { return nil }

	ctx, cancel := context.WithCancel(h.Ctx())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()

	eventually(t, func() bool { return m.Ready(ctx) == nil })
	first := <-workers
	(<-fatal)(errors.New("namespace tmplsvc not found"))

	eventually(t, func() bool { return attempts.Load() == 2 })
	testza.AssertTrue(t, first.stopped.Load(), "the dead worker is stopped before restarting")
	eventually(t, func() bool { return m.Ready(ctx) == nil })

	cancel()
	testza.AssertNil(t, <-done)
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestInit_DisabledStillRegistersClient(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := NewModule(WithEnabled(false))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	c, err := lakta.Invoke[client.Client](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, c)
}

func TestModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	newInstance := func(name string) *Module {
		m := NewModule(WithName(name), WithTarget("127.0.0.1:1"), WithTaskQueue("q"))
		m.startWorker = func(context.Context, func(error)) (stopper, error) { return &fakeWorker{}, nil }
		m.checkHealth = func(context.Context) error { return nil }
		return m
	}

	var names []string

	// The health registry rejects duplicate check names, so this also proves
	// each instance registers its own.
	err := lakta.NewRuntime(
		newInstance("orders"),
		newInstance("billing"),
		lakta.Provide(func() (*health.Health, error) { return health.New() }),
		lakta.Provide(func(instances lakta.Instances[client.Client]) {
			names = instances.Names()
			cancel()
		}),
	).RunContext(ctx)

	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"billing", "orders"}, names)
}
