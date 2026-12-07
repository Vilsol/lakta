package lakta_test

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

const (
	testDrainDelay = 50 * time.Millisecond
	// A delay no test waits out: one that does has failed.
	longDrainDelay = time.Minute
	promptly       = 5 * time.Second

	untilServing  = "the sync module to start"
	untilDraining = "the lifecycle to start draining"
	untilReturned = "the runtime to return"
)

// drainProbe is a sync module that serves until its context ends and records
// what the lifecycle said at that moment.
type drainProbe struct {
	lakta.SyncCtx

	lifecycle *lakta.Lifecycle
	serving   chan struct{}

	stoppedAt       atomic.Int64
	drainingAtStop  atomic.Bool
	runtimeCtxAlive atomic.Bool
}

func newDrainProbe() *drainProbe {
	return &drainProbe{serving: make(chan struct{})}
}

func (p *drainProbe) Init(l *lakta.Lifecycle) error {
	p.lifecycle = l
	return nil
}

func (p *drainProbe) Start(ctx context.Context) error {
	close(p.serving)
	<-ctx.Done()

	p.drainingAtStop.Store(p.lifecycle.Draining())
	p.runtimeCtxAlive.Store(p.RuntimeCtx().Err() == nil)
	p.stoppedAt.Store(time.Now().UnixNano())

	return nil
}

func (p *drainProbe) Shutdown(context.Context) error { return nil }

// run starts a runtime and returns the function that signals it to shut down
// and the channel its result arrives on.
func run(t *testing.T, modules ...lakta.Module) (context.CancelFunc, <-chan error) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	done := make(chan error, 1)
	go func() { done <- lakta.NewRuntime(modules...).RunContext(ctx) }()

	return cancel, done
}

func await[T any](t *testing.T, ch <-chan T, what string) T { //nolint:ireturn // generic helper
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(promptly):
		t.Fatalf("timed out waiting for %s", what)

		var zero T

		return zero
	}
}

func TestDrain_ReportsDrainingAndKeepsServingForTheDelay(t *testing.T) {
	t.Parallel()

	probe := newDrainProbe()
	signal, done := run(t, testkit.WithDrainDelay(testDrainDelay), probe)

	await(t, probe.serving, untilServing)
	testza.AssertFalse(t, probe.lifecycle.Draining())

	signalled := time.Now()
	signal()

	await(t, probe.lifecycle.DrainStarted(), untilDraining)
	testza.AssertTrue(t, probe.lifecycle.Draining())
	testza.AssertEqual(t, int64(0), probe.stoppedAt.Load(), "the sync module was stopped before the drain delay passed")

	testza.AssertNil(t, await(t, done, untilReturned))

	served := time.Unix(0, probe.stoppedAt.Load()).Sub(signalled)
	testza.AssertTrue(t, served >= testDrainDelay, "sync module stopped after %s, before the %s drain delay", served, testDrainDelay)
	testza.AssertTrue(t, served < promptly, "sync module kept serving for %s", served)
	testza.AssertTrue(t, probe.drainingAtStop.Load(), "draining must be observable before sync modules are stopped")
	testza.AssertTrue(t, probe.runtimeCtxAlive.Load(), "RuntimeCtx must outlive Start's context: in-flight requests are joined with it")
}

func TestDrain_AppliesWithoutSyncModules(t *testing.T) {
	t.Parallel()

	signal, done := run(t, testkit.WithDrainDelay(testDrainDelay), testkit.NewMockAsyncModule())

	signalled := time.Now()
	signal()

	testza.AssertNil(t, await(t, done, untilReturned))
	testza.AssertTrue(t, time.Since(signalled) >= testDrainDelay)
}

func TestDrain_NoDelayStopsAtOnce(t *testing.T) {
	t.Parallel()

	for name, modules := range map[string][]lakta.Module{
		"nothing provides a delay": nil,
		"zero":                     {testkit.WithDrainDelay(0)},
		"negative":                 {testkit.WithDrainDelay(-time.Second)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			probe := newDrainProbe()
			signal, done := run(t, append(modules, probe)...)

			await(t, probe.serving, untilServing)

			signalled := time.Now()
			signal()

			testza.AssertNil(t, await(t, done, untilReturned))
			testza.AssertTrue(t, time.Since(signalled) < time.Second, "shutdown without a drain delay took %s", time.Since(signalled))
			testza.AssertTrue(t, probe.drainingAtStop.Load())
		})
	}
}

func TestDrain_SyncModuleFailureDoesNotWait(t *testing.T) {
	t.Parallel()

	probe := newDrainProbe()
	failing := testkit.NewMockSyncModule()
	failing.BlockStart = make(chan struct{})
	failing.StartErr = errors.New("listener died")

	_, done := run(t, testkit.WithDrainDelay(longDrainDelay), probe, failing)

	await(t, probe.serving, untilServing)
	close(failing.BlockStart)

	err := await(t, done, "the runtime to return without waiting out the drain delay")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "listener died")
	testza.AssertTrue(t, probe.lifecycle.Draining(), "a service shutting down after a failure is not ready either")
}

func TestDrain_EndsWhenTheSyncModulesStopOnTheirOwn(t *testing.T) {
	t.Parallel()

	probe := newDrainProbe()
	quitter := testkit.NewMockSyncModule()
	quitter.BlockStart = make(chan struct{})

	signal, done := run(t, testkit.WithDrainDelay(longDrainDelay), probe, quitter)

	await(t, probe.serving, untilServing)
	signal()
	await(t, probe.lifecycle.DrainStarted(), untilDraining)

	// Nothing is left serving once a sync module returns: its siblings are stopped.
	close(quitter.BlockStart)

	testza.AssertNil(t, await(t, done, "the runtime to return without waiting out the drain delay"))
}

func TestDrain_LifecycleIsNeverAnUnmetDependency(t *testing.T) {
	t.Parallel()

	needsLifecycle := lakta.Provide(func(l *lakta.Lifecycle) *depTypeA {
		testza.AssertFalse(t, l.Draining())
		return &depTypeA{}
	})

	wiring, err := lakta.WiringOf(needsLifecycle)
	testza.AssertNil(t, err)
	testza.AssertLen(t, wiring.Required, 0)

	rt := lakta.NewRuntime(needsLifecycle)
	testza.AssertNil(t, rt.Validate())

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	testza.AssertNil(t, rt.RunContext(ctx))
}

//nolint:paralleltest // sends process-global signals; must run serially so no peer test catches them
func TestRun_SecondSignalCutsTheDrainDelay(t *testing.T) {
	probe := newDrainProbe()
	rt := lakta.NewRuntime(testkit.WithDrainDelay(longDrainDelay), probe)

	done := make(chan error, 1)
	go func() { done <- rt.Run() }()

	// Start is entered after Run installed its signal handler.
	await(t, probe.serving, untilServing)

	testza.AssertNil(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	await(t, probe.lifecycle.DrainStarted(), untilDraining)

	select {
	case err := <-done:
		t.Fatalf("Run returned during the drain delay: %v", err)
	case <-time.After(testDrainDelay):
	}

	testza.AssertEqual(t, int64(0), probe.stoppedAt.Load())

	testza.AssertNil(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	testza.AssertNil(t, await(t, done, "Run to return after the second signal"))
}
