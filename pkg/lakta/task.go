package lakta

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"github.com/sourcegraph/conc/panics"
)

// Kinds of background task.
const (
	// TaskJob is a run of a scheduled job.
	TaskJob = "job"
	// TaskPool is a function submitted to a worker pool.
	TaskPool = "pool"
	// TaskEvent is the delivery of an event to one handler.
	TaskEvent = "event"
	// TaskActivity is the execution of a workflow activity.
	TaskActivity = "activity"
)

// Task identifies a unit of background work to the middleware around it.
type Task struct {
	// Kind is one of the Task* constants.
	Kind string
	// Name is the job, the event type or the activity; empty where the work has no name.
	Name string
	// Instance is the name of the module instance running the task.
	Instance string
}

// TaskMiddleware wraps a background task: it runs next, or returns without
// running it. One middleware works in every module that runs tasks (scheduler,
// worker pool, event bus, workflow activities), in the slot it is given to.
type TaskMiddleware func(ctx context.Context, task Task, next func(context.Context) error) error

// TaskRunner runs tasks through a pipeline. The zero value runs them bare.
type TaskRunner struct {
	middleware []TaskMiddleware
}

// NewTaskRunner returns a runner applying the middleware outer to inner.
func NewTaskRunner(middleware ...TaskMiddleware) TaskRunner {
	return TaskRunner{middleware: middleware}
}

// BuildTaskRunner builds the pipeline's entries, each of which must be a
// TaskMiddleware, into a runner.
func BuildTaskRunner(ctx context.Context, slots Slots, supplied ...any) (TaskRunner, error) {
	values, err := slots.Build(ctx, supplied...)
	if err != nil {
		return TaskRunner{}, err
	}

	middleware := make([]TaskMiddleware, 0, len(values))
	for _, value := range values {
		mw, ok := As[TaskMiddleware](value.Value)
		if !ok {
			return TaskRunner{}, oops.With("slot", value.Slot.String()).
				Errorf("%s slot holds a %T, which is not a lakta.TaskMiddleware", value.Slot, value.Value)
		}
		middleware = append(middleware, mw)
	}

	return TaskRunner{middleware: middleware}, nil
}

// Run runs fn as task through the pipeline and returns what comes out of it.
func (r TaskRunner) Run(ctx context.Context, task Task, fn func(context.Context) error) error {
	next := fn
	for _, mw := range slices.Backward(r.middleware) {
		inner := next
		next = func(ctx context.Context) error { return mw(ctx, task, inner) }
	}

	return next(ctx)
}

// RunGuarded is Run for a module that runs tasks on goroutines of its own,
// where an escaped panic would end the process. SlotRecovery sits inside the
// outer slots and can be emptied, so a panic that gets past it is caught
// here, logged and returned as an error.
func (r TaskRunner) RunGuarded(ctx context.Context, task Task, fn func(context.Context) error) (err error) {
	// Recovered here and not through panics.Try, which allocates on every call.
	defer func() {
		if p := recover(); p != nil {
			recovered := panics.NewRecovered(1, p)
			slox.Error(ctx, "task panicked outside the recovery slot", slog.String("kind", task.Kind), slog.String("task", task.Name),
				slog.String("panic", recovered.String()))
			err = recovered.AsError()
		}
	}()

	return r.Run(ctx, task, fn)
}

// DefaultTaskSlots is the pipeline every task-running module starts from: the
// request ID, a log line for a failed task and panic recovery. Modules add
// their own telemetry, and options append to or replace any slot.
func DefaultTaskSlots() Slots {
	var slots Slots
	slots.SetDefault(SlotRequestID, NewConstructor(TaskRequestID))
	slots.SetDefault(SlotErrorBoundary, NewConstructor(TaskFailureLog))
	slots.SetDefault(SlotRecovery, NewConstructor(TaskRecovery))

	return slots
}

// DefaultTaskRunner is the built DefaultTaskSlots pipeline, for a task-running
// type constructed outside a module.
func DefaultTaskRunner() TaskRunner {
	return NewTaskRunner(TaskRequestID(), TaskFailureLog(), TaskRecovery())
}

// TaskRequestID keeps the request ID of whatever started the task, so its log
// lines join that request's, and gives a task nothing started a new one.
func TaskRequestID() TaskMiddleware {
	return func(ctx context.Context, _ Task, next func(context.Context) error) error {
		if id := RequestID(ctx); id == "" {
			ctx = WithRequestID(ctx, NewRequestID())
		} else {
			// The ID came with the context; the task's own span has not seen it.
			annotateSpan(ctx, id)
		}
		return next(ctx)
	}
}

// TaskRecovery turns a panic in the task into an error, which TaskFailureLog
// logs with its stack.
func TaskRecovery() TaskMiddleware {
	return func(ctx context.Context, _ Task, next func(context.Context) error) (err error) {
		// Recovered here and not through panics.Try, which allocates on every task.
		defer func() {
			if p := recover(); p != nil {
				recovered := panics.NewRecovered(1, p)
				err = recovered.AsError()
			}
		}()

		return next(ctx)
	}
}

// TaskFailureLog is the error boundary of a task. A task has no caller to
// render an error for, so the boundary logs the failure with its cause and
// passes the error on to the module, which decides what failing means there.
func TaskFailureLog() TaskMiddleware {
	return func(ctx context.Context, task Task, next func(context.Context) error) error {
		err := next(ctx)
		if err == nil {
			return nil
		}

		if recovered, ok := errors.AsType[*panics.ErrRecovered](err); ok {
			slox.ErrorAttrs(ctx, "task panicked", slog.String("kind", task.Kind), slog.String("task", task.Name),
				slog.String("panic", recovered.String()))
		} else {
			slox.ErrorAttrs(ctx, "task failed", slog.String("kind", task.Kind), slog.String("task", task.Name),
				slog.Any("error", err))
		}

		return err
	}
}

// TaskLog logs each finished task with its kind, name, outcome and duration.
// It is the access log of background work; a module whose tasks are few and
// named (scheduled jobs) puts it in SlotAccessLog by default.
func TaskLog() TaskMiddleware {
	return func(ctx context.Context, task Task, next func(context.Context) error) error {
		start := time.Now()
		err := next(ctx)

		code := "ok"
		if err != nil {
			code = "error"
		}
		slox.InfoAttrs(ctx, "finished task", slog.String("kind", task.Kind), slog.String("task", task.Name),
			slog.String("code", code), slog.Int64("duration_ms", time.Since(start).Milliseconds()))

		return err
	}
}

// TaskDeadline bounds how long a task may run: the context it is given is
// cancelled after d. It returns nil, and so fills nothing, when d is not
// positive.
func TaskDeadline(d time.Duration) TaskMiddleware {
	if d <= 0 {
		return nil
	}

	return func(ctx context.Context, _ Task, next func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()

		return next(ctx)
	}
}

// NewRequestID returns a new request ID: a UUIDv7, which sorts by creation
// time and which every server transport accepts when it is forwarded.
func NewRequestID() string {
	const (
		timestampShift = 16 // the 48-bit millisecond timestamp fills the top of the first 8 bytes
		versionMask    = 0x0f
		version        = 0x70
		variantMask    = 0x3f
		variant        = 0x80
	)

	var id [16]byte
	binary.BigEndian.PutUint64(id[:8], uint64(time.Now().UnixMilli())<<timestampShift)
	_, _ = rand.Read(id[6:]) // crypto/rand.Read never fails
	id[6] = id[6]&versionMask | version
	id[8] = id[8]&variantMask | variant

	var text [36]byte
	hex.Encode(text[0:8], id[0:4])
	hex.Encode(text[9:13], id[4:6])
	hex.Encode(text[14:18], id[6:8])
	hex.Encode(text[19:23], id[8:10])
	hex.Encode(text[24:36], id[10:16])
	text[8], text[13], text[18], text[23] = '-', '-', '-', '-'

	return string(text[:])
}
