package bus_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/events/bus"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/slox"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

const (
	taskFailed   = "task failed"
	taskPanicked = "task panicked"
	eventName    = "bus_test.userCreated"
	orders       = "orders"
)

var errBoom = errors.New("boom")

// moduleBus returns the bus of a module built with options and loaded from data.
func moduleBus(t *testing.T, data map[string]any, options ...bus.Option) *bus.Bus {
	t.Helper()

	h := testkit.NewHarness(t)
	m := bus.NewModule(options...)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(data, "."), nil))
	testza.AssertNoError(t, m.LoadConfig(k))
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	b, err := lakta.Invoke[*bus.Bus](h.Ctx())
	testza.AssertNoError(t, err)

	return b
}

// deliver publishes events to an async handler and returns once the whole
// pipeline around each delivery has finished.
func deliver(ctx context.Context, t *testing.T, b *bus.Bus, handler bus.Handler[userCreated], events ...userCreated) {
	t.Helper()

	bus.SubscribeAsync(b, handler)
	for _, event := range events {
		testza.AssertNoError(t, bus.Publish(ctx, b, event))
	}
	testza.AssertNoError(t, b.Close(t.Context()))
}

func succeed(context.Context, userCreated) error { return nil }

// failOrPanic fails on event 1 and panics on event 2.
func failOrPanic(_ context.Context, e userCreated) error {
	switch e.ID {
	case 1:
		return errBoom
	case 2:
		panic("kaboom")
	default:
		return nil
	}
}

// trail records which middleware ran, in order.
type trail struct {
	mu     sync.Mutex
	labels []string
}

func (tr *trail) mark(label string) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		tr.mu.Lock()
		tr.labels = append(tr.labels, label)
		tr.mu.Unlock()

		return next(ctx)
	}
}

func (tr *trail) seen() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	return slices.Clone(tr.labels)
}

type counter struct {
	deliveries atomic.Int64
}

func countDeliveries(c *counter) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		c.deliveries.Add(1)
		return next(ctx)
	}
}

func TestSlots_RunInSlotOrderWhateverTheOptionOrder(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	b := moduleBus(t, nil,
		bus.WithSlot(lakta.SlotUser, tr.mark("user-1")),
		bus.WithSlot(lakta.SlotLimits, tr.mark("limits")),
		bus.WithSlot(lakta.SlotUser, tr.mark("user-2")),
		bus.WithSlot(lakta.SlotTelemetry, tr.mark("telemetry")),
	)

	deliver(t.Context(), t, b, succeed, userCreated{ID: 1})

	testza.AssertEqual(t, []string{"telemetry", "limits", "user-1", "user-2"}, tr.seen())
}

func TestReplaceSlot_DiscardsEarlierEntries(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	b := moduleBus(t, nil,
		bus.WithSlot(lakta.SlotUser, tr.mark("dropped")),
		bus.ReplaceSlot(lakta.SlotUser, tr.mark("kept")),
	)

	deliver(t.Context(), t, b, succeed, userCreated{ID: 1})

	testza.AssertEqual(t, []string{"kept"}, tr.seen())
}

func TestPipeline_SyncHandlersStayOutsideIt(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))

	tr := &trail{}
	b := moduleBus(t, nil, bus.WithSlot(lakta.SlotUser, tr.mark("user")))

	bus.Subscribe(b, failOrPanic)

	testza.AssertErrorIs(t, bus.Publish(ctx, b, userCreated{ID: 1}), errBoom)
	testza.AssertNotNil(t, bus.Publish(ctx, b, userCreated{ID: 2}))

	testza.AssertEqual(t, 0, len(tr.seen()))
	testza.AssertEqual(t, 0, spy.count())
}

func TestPipeline_FailureAndPanicAreLoggedWithKindAndTask(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))

	deliver(ctx, t, moduleBus(t, nil), failOrPanic, userCreated{ID: 1}, userCreated{ID: 2}, userCreated{ID: 3})

	for _, msg := range []string{taskFailed, taskPanicked} {
		testza.AssertEqual(t, lakta.TaskEvent, spy.attr(msg, "kind"), msg)
		testza.AssertEqual(t, eventName, spy.attr(msg, "task"), msg)
	}

	// No telemetry or access log by default: a delivery that succeeds logs nothing.
	testza.AssertEqual(t, 2, spy.count())
}

func TestNewBus_BusOutsideAModuleLogsAndRecovers(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))

	deliver(ctx, t, bus.NewBus(0), failOrPanic, userCreated{ID: 1}, userCreated{ID: 2})

	for _, msg := range []string{taskFailed, taskPanicked} {
		testza.AssertEqual(t, lakta.TaskEvent, spy.attr(msg, "kind"), msg)
		testza.AssertEqual(t, eventName, spy.attr(msg, "task"), msg)
	}
}

func TestReplaceSlot_WithoutValuesRemovesTheDefault(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))

	deliver(ctx, t, moduleBus(t, nil, bus.ReplaceSlot(lakta.SlotErrorBoundary)), failOrPanic, userCreated{ID: 1})

	testza.AssertEqual(t, 0, spy.count())
}

func TestWithSlot_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	c := &counter{}
	h := testkit.WithValue(testkit.NewHarness(t), c)
	m := bus.NewModule(bus.WithSlot(lakta.SlotUser, countDeliveries))

	testza.AssertNoError(t, lakta.NewRuntime(m, lakta.Provide(func() *counter { return c })).Validate())
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(m).Validate(), lakta.ErrUnmetDependency))

	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	b, err := lakta.Invoke[*bus.Bus](h.Ctx())
	testza.AssertNoError(t, err)

	deliver(t.Context(), t, b, succeed, userCreated{ID: 1}, userCreated{ID: 2})

	testza.AssertEqual(t, int64(2), c.deliveries.Load())
}

func TestWithSlot_RejectsWhatIsNotATaskMiddleware(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { bus.WithSlot(lakta.SlotUser, "not a middleware") })
	testza.AssertPanics(t, func() { bus.ReplaceSlot(lakta.SlotUser, func() string { return "" }) })
}

func TestWithRequiredSlots_EmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	m := bus.NewModule(bus.WithRequiredSlots(lakta.SlotLimits, lakta.SlotRecovery))

	err := lakta.InitModule(testkit.NewHarness(t).Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: limits")
}

func TestPipeline_DeliveryCarriesIdentityRequestIDAndDeadline(t *testing.T) {
	t.Parallel()

	type observed struct {
		task        lakta.Task
		requestID   string
		hasDeadline bool
	}

	got := make(chan observed, 2)
	b := moduleBus(t, map[string]any{"modules.events.bus.orders.default_deadline": "1m"},
		bus.WithName(orders),
		bus.WithSlot(lakta.SlotUser, func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
			_, hasDeadline := ctx.Deadline()
			got <- observed{task: task, requestID: lakta.RequestID(ctx), hasDeadline: hasDeadline}

			return next(ctx)
		}),
	)
	bus.SubscribeAsync(b, succeed)

	testza.AssertNoError(t, bus.Publish(t.Context(), b, userCreated{ID: 1}))
	fresh := waitFor(t, got)
	testza.AssertEqual(t, lakta.Task{Kind: lakta.TaskEvent, Name: eventName, Instance: orders}, fresh.task)
	testza.AssertNotEqual(t, "", fresh.requestID)
	testza.AssertTrue(t, fresh.hasDeadline)

	// An event published from a request keeps that request's ID.
	testza.AssertNoError(t, bus.Publish(lakta.WithRequestID(t.Context(), "req-1"), b, userCreated{ID: 2}))
	testza.AssertEqual(t, "req-1", waitFor(t, got).requestID)
}

func TestPipeline_DefaultDeadlineCancelsTheHandler(t *testing.T) {
	t.Parallel()

	b := moduleBus(t, map[string]any{"modules.events.bus.default.default_deadline": "20ms"})

	cause := make(chan error, 1)
	bus.SubscribeAsync(b, func(ctx context.Context, _ userCreated) error {
		<-ctx.Done()
		cause <- ctx.Err()

		return nil
	})

	testza.AssertNoError(t, bus.Publish(t.Context(), b, userCreated{ID: 1}))
	testza.AssertErrorIs(t, waitFor(t, cause), context.DeadlineExceeded)
}

func TestPipeline_NoDeadlineByDefault(t *testing.T) {
	t.Parallel()

	b := moduleBus(t, nil)

	hasDeadline := make(chan bool, 1)
	bus.SubscribeAsync(b, func(ctx context.Context, _ userCreated) error {
		_, ok := ctx.Deadline()
		hasDeadline <- ok

		return nil
	})

	testza.AssertNoError(t, bus.Publish(t.Context(), b, userCreated{ID: 1}))
	testza.AssertFalse(t, waitFor(t, hasDeadline))
}

type logSpy struct {
	mu    sync.Mutex
	attrs map[string]map[string]string // by message; the last record wins
	total int
}

func newLogSpy() *logSpy { return &logSpy{attrs: make(map[string]map[string]string)} }

func (s *logSpy) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSpy) Handle(_ context.Context, r slog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	attrs := make(map[string]string)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	s.attrs[r.Message] = attrs
	s.total++

	return nil
}

func (s *logSpy) WithAttrs([]slog.Attr) slog.Handler { return s }

func (s *logSpy) WithGroup(string) slog.Handler { return s }

// attr returns an attribute of the last record logged with msg.
func (s *logSpy) attr(msg, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.attrs[msg][key]
}

func (s *logSpy) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.total
}
