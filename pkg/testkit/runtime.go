package testkit

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Vilsol/lakta/pkg/lakta"
)

// naturalCompletionGrace is how long Shutdown waits for RunContext to finish on its own
// before sending a cancellation signal. Errors from init or start return in microseconds,
// so 100ms is ample on any hardware.
const naturalCompletionGrace = 100 * time.Millisecond

// RuntimeHarness starts a Runtime in a goroutine and provides a way to trigger graceful shutdown.
type RuntimeHarness struct {
	t      *testing.T
	once   sync.Once
	cancel context.CancelFunc
	done   chan error
	err    error
}

// NewRuntimeHarness creates a Runtime with the given modules, starts it, and returns once
// every module is initialized and async modules have started (or boot has failed, in which
// case Shutdown returns the error). t.Cleanup ensures Shutdown is called if the test does not
// call it explicitly.
func NewRuntimeHarness(t *testing.T, modules ...lakta.Module) *RuntimeHarness {
	t.Helper()
	return newRuntimeHarnessCtx(t, context.Background(), modules...)
}

// newRuntimeHarnessCtx is NewRuntimeHarness with a caller-supplied parent context,
// letting a Slice boot the runtime with its pre-seeded injector context so that
// grace-period Shutdown, t.Cleanup, and the natural-completion race come for free.
func newRuntimeHarnessCtx(t *testing.T, parent context.Context, modules ...lakta.Module) *RuntimeHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)

	h := &RuntimeHarness{
		t:      t,
		cancel: cancel,
		done:   make(chan error, 1),
	}

	rt := lakta.NewRuntime(modules...)
	go func() {
		h.done <- rt.RunContext(ctx)
	}()

	// Returning before Init has run would let a test read DI too early.
	select {
	case <-rt.Ready():
	case err := <-h.done:
		h.done <- err
	}

	t.Cleanup(func() {
		_ = h.Shutdown()
	})

	return h
}

// Shutdown waits for RunContext to complete naturally, then cancels the context if it hasn't yet.
// Safe to call multiple times; only the first call has effect.
func (h *RuntimeHarness) Shutdown() error {
	h.once.Do(func() {
		// Give RunContext a chance to complete on its own (e.g. after init/start error or
		// after all non-blocking starts complete). This avoids a race where our cancel()
		// preempts a natural completion via startDone in the runtime's select.
		select {
		case h.err = <-h.done:
			h.cancel()
		case <-time.After(naturalCompletionGrace):
			h.cancel()
			h.err = <-h.done
		}
	})
	return h.err
}

// Err returns the RunContext error without blocking (only valid after Shutdown).
func (h *RuntimeHarness) Err() error {
	return h.err
}

// WithDrainDelay returns a module that provides the runtime's drain delay, the
// way the config module does in a service. A harness runtime has none, so its
// Shutdown stops everything at once; a test of what a module does while the
// service drains adds this.
func WithDrainDelay(d time.Duration) lakta.Module { //nolint:ireturn // what NewRuntime takes
	return lakta.Provide(func() lakta.DrainDelay { return lakta.DrainDelay(d) })
}

const (
	waitForAddrTimeout  = 2 * time.Second
	waitForAddrInterval = 10 * time.Millisecond

	waitForClosedTimeout = 5 * time.Second
	dialTimeout          = 200 * time.Millisecond
)

// addrProvider is implemented by server modules that expose their bound listener address.
type addrProvider interface {
	Addr() net.Addr
}

// WaitForAddr polls until m.Addr() returns a non-nil value or times out after 2 seconds.
// Used in server module tests to wait for the listener to be bound before making connections.
func WaitForAddr(t *testing.T, m addrProvider) net.Addr {
	t.Helper()
	deadline := time.Now().Add(waitForAddrTimeout)
	for time.Now().Before(deadline) {
		if addr := m.Addr(); addr != nil {
			return addr
		}
		time.Sleep(waitForAddrInterval)
	}
	t.Fatal("timed out waiting for server address")
	return nil
}

// WaitForClosed polls until nothing accepts connections on addr or times out
// after 5 seconds. Used in server module tests to wait for the moment a
// stopping server closes its listener.
func WaitForClosed(t *testing.T, addr net.Addr) {
	t.Helper()
	dialer := net.Dialer{Timeout: dialTimeout}
	deadline := time.Now().Add(waitForClosedTimeout)
	for time.Now().Before(deadline) {
		conn, err := dialer.DialContext(context.Background(), addr.Network(), addr.String())
		if err != nil {
			return
		}
		_ = conn.Close()
		time.Sleep(waitForAddrInterval)
	}
	t.Fatal("timed out waiting for the listener to close")
}
