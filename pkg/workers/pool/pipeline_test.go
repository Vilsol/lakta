package pool_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/lakta/pkg/workers/pool"
	"github.com/Vilsol/slox"
)

const (
	taskFailed   = "task failed"
	taskPanicked = "task panicked"
	emails       = "emails"
	ioInstance   = "io"
)

var errBoom = errors.New("boom")

// modulePool returns the one pool of a module built with options.
func modulePool(t *testing.T, data map[string]any, options ...pool.Option) *pool.Pool {
	t.Helper()

	reg, _ := setup(t, data, append(options, pool.WithPool(emails, pool.PoolConfig{Workers: 1}))...)
	p, err := reg.Get(emails)
	testza.AssertNoError(t, err)

	return p
}

// drain submits fn and returns once the whole pipeline around it has finished.
func drain(ctx context.Context, t *testing.T, p *pool.Pool, fn func(ctx context.Context) error) {
	t.Helper()
	testza.AssertNoError(t, p.Submit(ctx, fn))
	testza.AssertNoError(t, p.Close(t.Context()))
}

func succeed(context.Context) error { return nil }

func fail(context.Context) error { return errBoom }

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
	tasks atomic.Int64
}

func countTasks(c *counter) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		c.tasks.Add(1)
		return next(ctx)
	}
}

func TestSlots_RunInSlotOrderWhateverTheOptionOrder(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	p := modulePool(t, nil,
		pool.WithSlot(lakta.SlotUser, tr.mark("user-1")),
		pool.WithSlot(lakta.SlotLimits, tr.mark("limits")),
		pool.WithSlot(lakta.SlotUser, tr.mark("user-2")),
		pool.WithSlot(lakta.SlotTelemetry, tr.mark("telemetry")),
	)

	drain(t.Context(), t, p, succeed)

	testza.AssertEqual(t, []string{"telemetry", "limits", "user-1", "user-2"}, tr.seen())
}

func TestReplaceSlot_DiscardsEarlierEntries(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	p := modulePool(t, nil,
		pool.WithSlot(lakta.SlotUser, tr.mark("dropped")),
		pool.ReplaceSlot(lakta.SlotUser, tr.mark("kept")),
	)

	drain(t.Context(), t, p, succeed)

	testza.AssertEqual(t, []string{"kept"}, tr.seen())
}

func TestPipeline_FailureAndPanicAreLoggedWithKindAndTask(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))
	p := modulePool(t, nil)

	testza.AssertNoError(t, p.Submit(ctx, fail))
	testza.AssertNoError(t, p.Submit(ctx, func(context.Context) error { panic("kaboom") }))
	drain(ctx, t, p, succeed)

	for _, msg := range []string{taskFailed, taskPanicked} {
		testza.AssertEqual(t, lakta.TaskPool, spy.attr(msg, "kind"), msg)
		testza.AssertEqual(t, emails, spy.attr(msg, "task"), msg)
	}

	// No telemetry or access log by default: a task that succeeds logs nothing.
	testza.AssertEqual(t, 2, spy.count())
}

func TestNew_PoolOutsideAModuleLogsAndRecovers(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))
	p := pool.New(pool.PoolConfig{Workers: 1})

	testza.AssertNoError(t, p.Submit(ctx, fail))
	drain(ctx, t, p, func(context.Context) error { panic("kaboom") })

	for _, msg := range []string{taskFailed, taskPanicked} {
		testza.AssertEqual(t, lakta.TaskPool, spy.attr(msg, "kind"), msg)
		testza.AssertEqual(t, "", spy.attr(msg, "task"), msg)
	}
}

func TestReplaceSlot_WithoutValuesRemovesTheDefault(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))
	p := modulePool(t, nil, pool.ReplaceSlot(lakta.SlotErrorBoundary))

	drain(ctx, t, p, fail)

	testza.AssertEqual(t, 0, spy.count())
}

func TestWithSlot_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	c := &counter{}
	h := testkit.WithValue(testkit.NewHarness(t), c)
	m := pool.NewModule(
		pool.WithPool(emails, pool.PoolConfig{Workers: 1}),
		pool.WithSlot(lakta.SlotUser, countTasks),
	)

	testza.AssertNoError(t, lakta.NewRuntime(m, lakta.Provide(func() *counter { return c })).Validate())
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(m).Validate(), lakta.ErrUnmetDependency))

	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	reg, err := lakta.Invoke[*pool.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	p, err := reg.Get(emails)
	testza.AssertNoError(t, err)

	drain(t.Context(), t, p, succeed)

	testza.AssertEqual(t, int64(1), c.tasks.Load())
}

func TestWithSlot_RejectsWhatIsNotATaskMiddleware(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { pool.WithSlot(lakta.SlotUser, "not a middleware") })
	testza.AssertPanics(t, func() { pool.ReplaceSlot(lakta.SlotUser, func() string { return "" }) })
}

func TestWithRequiredSlots_EmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	m := pool.NewModule(pool.WithRequiredSlots(lakta.SlotLimits, lakta.SlotRecovery))

	err := lakta.InitModule(testkit.NewHarness(t).Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: limits")
}

func TestPipeline_TaskCarriesIdentityRequestIDAndDeadline(t *testing.T) {
	t.Parallel()

	type observed struct {
		task        lakta.Task
		requestID   string
		hasDeadline bool
	}

	got := make(chan observed, 2)
	p := modulePool(t, map[string]any{"modules.workers.pool.io.default_deadline": "1m"},
		pool.WithName(ioInstance),
		pool.WithSlot(lakta.SlotUser, func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
			_, hasDeadline := ctx.Deadline()
			got <- observed{task: task, requestID: lakta.RequestID(ctx), hasDeadline: hasDeadline}

			return next(ctx)
		}),
	)

	testza.AssertNoError(t, p.Submit(t.Context(), succeed))
	fresh := waitFor(t, got)
	testza.AssertEqual(t, lakta.Task{Kind: lakta.TaskPool, Name: emails, Instance: ioInstance}, fresh.task)
	testza.AssertNotEqual(t, "", fresh.requestID)
	testza.AssertTrue(t, fresh.hasDeadline)

	// A task submitted from a request keeps that request's ID.
	testza.AssertNoError(t, p.Submit(lakta.WithRequestID(t.Context(), "req-1"), succeed))
	testza.AssertEqual(t, "req-1", waitFor(t, got).requestID)
}

func TestPipeline_DefaultDeadlineCancelsTheTask(t *testing.T) {
	t.Parallel()

	p := modulePool(t, map[string]any{"modules.workers.pool.default.default_deadline": "20ms"})

	cause := make(chan error, 1)
	testza.AssertNoError(t, p.Submit(t.Context(), func(ctx context.Context) error {
		<-ctx.Done()
		cause <- ctx.Err()

		return nil
	}))

	testza.AssertErrorIs(t, waitFor(t, cause), context.DeadlineExceeded)
}

func TestPipeline_NoDeadlineByDefault(t *testing.T) {
	t.Parallel()

	p := modulePool(t, nil)

	hasDeadline := make(chan bool, 1)
	testza.AssertNoError(t, p.Submit(t.Context(), func(ctx context.Context) error {
		_, ok := ctx.Deadline()
		hasDeadline <- ok

		return nil
	}))

	testza.AssertFalse(t, waitFor(t, hasDeadline))
}

// Middleware has to see the real outcome of every task, so a future's error
// is not hidden from the pipeline.
func TestSubmitResult_ErrorGoesToTheFutureAndThroughThePipeline(t *testing.T) {
	t.Parallel()

	spy := newLogSpy()
	ctx := slox.Into(t.Context(), slog.New(spy))
	p := modulePool(t, nil)

	f, err := pool.SubmitResult(ctx, p, func(context.Context) (int, error) { return 0, errBoom })
	testza.AssertNoError(t, err)

	_, err = f.Get(ctx)
	testza.AssertErrorIs(t, err, errBoom)

	testza.AssertNoError(t, p.Close(t.Context()))
	testza.AssertEqual(t, 1, spy.count())
}

func TestSubmitResult_TaskRefusedByMiddlewareCompletesTheFuture(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		refusal error
		want    error
	}{
		"with an error":    {errBoom, errBoom},
		"without an error": {nil, pool.ErrTaskNotRun},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := modulePool(t, nil, pool.WithSlot(lakta.SlotLimits,
				func(context.Context, lakta.Task, func(context.Context) error) error { return tt.refusal }))

			f, err := pool.SubmitResult(t.Context(), p, func(context.Context) (int, error) { return 1, nil })
			testza.AssertNoError(t, err)

			_, err = f.Get(t.Context())
			testza.AssertErrorIs(t, err, tt.want)
		})
	}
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
