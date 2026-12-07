package scheduler_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/lakta/pkg/workers/scheduler"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

const (
	taskFailed   = "task failed"
	taskPanicked = "task panicked"
	taskFinished = "finished task"
	job          = "j"
	reports      = "reports"
)

var errBoom = errors.New("boom")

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

func signal(done chan<- struct{}) func(context.Context) error {
	return func(context.Context) error {
		done <- struct{}{}
		return nil
	}
}

func countRuns(tl *tally) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		tl.runs.Add(1)
		return next(ctx)
	}
}

func TestSlots_RunInSlotOrderWhateverTheOptionOrder(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	done := make(chan struct{}, 1)
	sched, _, _ := setup(t, nil,
		scheduler.WithSlot(lakta.SlotUser, tr.mark("user-1")),
		scheduler.WithSlot(lakta.SlotLimits, tr.mark("limits")),
		scheduler.WithSlot(lakta.SlotUser, tr.mark("user-2")),
		scheduler.WithSlot(lakta.SlotTelemetry, tr.mark("telemetry")),
		scheduler.WithJob(job, everyHour, signal(done)),
	)

	testza.AssertNoError(t, sched.RunNow(job))
	waitFor(t, done)

	testza.AssertEqual(t, []string{"telemetry", "limits", "user-1", "user-2"}, tr.seen())
}

func TestReplaceSlot_DiscardsEarlierEntries(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	done := make(chan struct{}, 1)
	sched, _, _ := setup(t, nil,
		scheduler.WithSlot(lakta.SlotUser, tr.mark("dropped")),
		scheduler.ReplaceSlot(lakta.SlotUser, tr.mark("kept")),
		scheduler.WithJob(job, everyHour, signal(done)),
	)

	testza.AssertNoError(t, sched.RunNow(job))
	waitFor(t, done)

	testza.AssertEqual(t, []string{"kept"}, tr.seen())
}

func TestPipeline_FailedRunIsLoggedWithKindAndTask(t *testing.T) {
	t.Parallel()

	sched, _, spy := setup(t, nil, scheduler.WithJob(job, everyHour, func(context.Context) error { return errBoom }))

	testza.AssertNoError(t, sched.RunNow(job))
	waitUntil(t, func() bool { return spy.contains(taskFinished) }, "run to finish")

	testza.AssertEqual(t, lakta.TaskJob, spy.attr(taskFailed, "kind"))
	testza.AssertEqual(t, job, spy.attr(taskFailed, "task"))
	testza.AssertEqual(t, "error", spy.attr(taskFinished, "code"))
}

func TestReplaceSlot_WithoutValuesRemovesTheDefault(t *testing.T) {
	t.Parallel()

	sched, _, spy := setup(t, nil,
		scheduler.ReplaceSlot(lakta.SlotErrorBoundary),
		scheduler.WithJob(job, everyHour, func(context.Context) error { return errBoom }),
	)

	testza.AssertNoError(t, sched.RunNow(job))
	waitUntil(t, func() bool { return spy.contains(taskFinished) }, "run to finish")

	testza.AssertFalse(t, spy.contains(taskFailed))
}

func TestWithSlot_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	tl := newTally()
	h := testkit.WithValue(testkit.NewHarness(t), tl)

	done := make(chan struct{}, 1)
	m := scheduler.NewModule(
		scheduler.WithSlot(lakta.SlotUser, countRuns),
		scheduler.WithJob(job, everyHour, signal(done)),
	)

	testza.AssertNoError(t, lakta.NewRuntime(m, lakta.Provide(newTally)).Validate())
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(m).Validate(), lakta.ErrUnmetDependency))

	testza.AssertNoError(t, initScheduler(t, h, m).RunNow(job))
	waitFor(t, done)

	testza.AssertEqual(t, int64(1), tl.runs.Load())
}

func TestWithSlot_RejectsWhatIsNotATaskMiddleware(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { scheduler.WithSlot(lakta.SlotUser, "not a middleware") })
	testza.AssertPanics(t, func() { scheduler.ReplaceSlot(lakta.SlotUser, func() string { return "" }) })
}

func TestWithRequiredSlots_EmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	m := scheduler.NewModule(scheduler.WithRequiredSlots(lakta.SlotAuth, lakta.SlotRecovery))

	err := lakta.InitModule(testkit.NewHarness(t).Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth")
}

func TestPipeline_RunCarriesTaskRequestIDAndDeadline(t *testing.T) {
	t.Parallel()

	type observed struct {
		task        lakta.Task
		requestID   string
		hasDeadline bool
	}

	got := make(chan observed, 1)
	sched, _, _ := setup(t, map[string]any{"modules.workers.scheduler.reports.default_deadline": "1m"},
		scheduler.WithName(reports),
		scheduler.WithSlot(lakta.SlotUser, func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
			_, hasDeadline := ctx.Deadline()
			got <- observed{task: task, requestID: lakta.RequestID(ctx), hasDeadline: hasDeadline}

			return next(ctx)
		}),
		scheduler.WithJob(job, everyHour, noop),
	)

	testza.AssertNoError(t, sched.RunNow(job))
	seen := waitFor(t, got)

	testza.AssertEqual(t, lakta.Task{Kind: lakta.TaskJob, Name: job, Instance: reports}, seen.task)
	testza.AssertNotEqual(t, "", seen.requestID)
	testza.AssertTrue(t, seen.hasDeadline)
}

func TestPipeline_DefaultDeadlineCancelsTheRun(t *testing.T) {
	t.Parallel()

	cause := make(chan error, 1)
	sched, _, _ := setup(t, map[string]any{"modules.workers.scheduler.default.default_deadline": "20ms"},
		scheduler.WithJob(job, everyHour, func(ctx context.Context) error {
			<-ctx.Done()
			cause <- ctx.Err()

			return nil
		}),
	)

	testza.AssertNoError(t, sched.RunNow(job))
	testza.AssertErrorIs(t, waitFor(t, cause), context.DeadlineExceeded)
}

func TestPipeline_NoDeadlineByDefault(t *testing.T) {
	t.Parallel()

	hasDeadline := make(chan bool, 1)
	sched, _, _ := setup(t, nil, scheduler.WithJob(job, everyHour, func(ctx context.Context) error {
		_, ok := ctx.Deadline()
		hasDeadline <- ok

		return nil
	}))

	testza.AssertNoError(t, sched.RunNow(job))
	testza.AssertFalse(t, waitFor(t, hasDeadline))
}

func TestPipeline_SurvivesHotReload(t *testing.T) {
	t.Parallel()

	tr := &trail{}
	done := make(chan struct{}, 1)
	sched, m, _ := setup(t, nil,
		scheduler.WithSlot(lakta.SlotUser, tr.mark("user")),
		scheduler.WithJob(job, everyHour, signal(done)),
	)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{prefix + job + ".schedule": threeHours}, "."), nil))
	m.OnReload(k)

	testza.AssertEqual(t, threeHours, sched.Jobs()[0].Schedule)
	testza.AssertNoError(t, sched.RunNow(job))
	waitFor(t, done)

	testza.AssertEqual(t, []string{"user"}, tr.seen())
}
