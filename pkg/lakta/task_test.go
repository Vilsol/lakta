package lakta_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"regexp"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
)

var errTask = errors.New("disk full")

func trace(name string, order *[]string) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		*order = append(*order, name)
		return next(ctx)
	}
}

func TestBuildTaskRunner_RunsSlotsOuterToInnerWhateverTheOptionOrder(t *testing.T) {
	t.Parallel()

	var order []string

	var slots lakta.Slots
	slots.Append(lakta.SlotUser, lakta.ConstructorFor[lakta.TaskMiddleware]("test", trace("user", &order)))
	slots.Append(lakta.SlotLimits, lakta.ConstructorFor[lakta.TaskMiddleware]("test", trace("limits", &order)))
	slots.Append(lakta.SlotTelemetry, lakta.ConstructorFor[lakta.TaskMiddleware]("test", trace("telemetry", &order)))
	// A constructor is resolved like any other: here it needs nothing.
	slots.Append(lakta.SlotLimits, lakta.ConstructorFor[lakta.TaskMiddleware]("test", func() lakta.TaskMiddleware {
		return trace("limits-2", &order)
	}))

	runner, err := lakta.BuildTaskRunner(lakta.NewContext(t.Context()), slots)
	testza.AssertNil(t, err)

	testza.AssertNil(t, runner.Run(t.Context(), lakta.Task{Kind: lakta.TaskJob}, func(context.Context) error {
		order = append(order, "task")
		return nil
	}))
	testza.AssertEqual(t, []string{"telemetry", "limits", "limits-2", "user", "task"}, order)
}

func TestBuildTaskRunner_RejectsAnEntryThatIsNotTaskMiddleware(t *testing.T) {
	t.Parallel()

	var slots lakta.Slots
	slots.Append(lakta.SlotUser, lakta.NewConstructor(func() string { return "not middleware" }))

	_, err := lakta.BuildTaskRunner(lakta.NewContext(t.Context()), slots)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "user slot holds a string")
}

func TestTaskRunner_ZeroValueRunsTheTaskBare(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, errTask, lakta.TaskRunner{}.Run(t.Context(), lakta.Task{}, func(context.Context) error { return errTask }))
}

func TestDefaultTaskSlots_LogFailuresAndPanicsWithARequestID(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	ctx := slox.Into(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))

	runner, err := lakta.BuildTaskRunner(lakta.NewContext(t.Context()), lakta.DefaultTaskSlots())
	testza.AssertNil(t, err)

	task := lakta.Task{Kind: lakta.TaskJob, Name: "cleanup"}

	var seen string
	testza.AssertNil(t, runner.Run(ctx, task, func(ctx context.Context) error {
		seen = lakta.RequestID(ctx)
		return nil
	}))
	testza.AssertNotEqual(t, "", seen)
	testza.AssertEqual(t, "", logs.String())

	// A task started by a request keeps that request's ID.
	testza.AssertNil(t, runner.Run(lakta.WithRequestID(ctx, "inherited"), task, func(ctx context.Context) error {
		seen = lakta.RequestID(ctx)
		return nil
	}))
	testza.AssertEqual(t, "inherited", seen)

	testza.AssertErrorIs(t, runner.Run(ctx, task, func(context.Context) error { return errTask }), errTask)
	testza.AssertContains(t, logs.String(), `"msg":"task failed"`)
	testza.AssertContains(t, logs.String(), `"task":"cleanup"`)
	testza.AssertContains(t, logs.String(), `"error":"disk full"`)
	testza.AssertContains(t, logs.String(), `"request_id":"`)

	logs.Reset()
	testza.AssertNotNil(t, runner.Run(ctx, task, func(context.Context) error { panic("boom") }))
	testza.AssertContains(t, logs.String(), `"msg":"task panicked"`)
	testza.AssertContains(t, logs.String(), "boom")
}

func TestTaskRunner_RunGuardedHoldsWithoutTheRecoverySlot(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	ctx := slox.Into(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))

	slots := lakta.DefaultTaskSlots()
	slots.Replace(lakta.SlotRecovery)

	runner, err := lakta.BuildTaskRunner(lakta.NewContext(t.Context()), slots)
	testza.AssertNil(t, err)

	testza.AssertNotNil(t, runner.RunGuarded(ctx, lakta.Task{Kind: lakta.TaskPool}, func(context.Context) error { panic("boom") }))
	testza.AssertContains(t, logs.String(), "task panicked outside the recovery slot")
	testza.AssertNil(t, runner.RunGuarded(ctx, lakta.Task{Kind: lakta.TaskPool}, func(context.Context) error { return nil }))
}

func TestTaskLog_OneLinePerFinishedTask(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	ctx := slox.Into(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
	runner := lakta.NewTaskRunner(lakta.TaskLog())

	testza.AssertNil(t, runner.Run(ctx, lakta.Task{Kind: lakta.TaskJob, Name: "cleanup"}, func(context.Context) error { return nil }))
	testza.AssertContains(t, logs.String(), `"msg":"finished task","kind":"job","task":"cleanup","code":"ok","duration_ms":`)

	logs.Reset()
	testza.AssertNotNil(t, runner.Run(ctx, lakta.Task{Kind: lakta.TaskEvent}, func(context.Context) error { return errTask }))
	testza.AssertContains(t, logs.String(), `"code":"error"`)
}

func TestTaskDeadline_BoundsTheTaskAndZeroFillsNothing(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, lakta.TaskDeadline(0))

	runner := lakta.NewTaskRunner(lakta.TaskDeadline(10 * time.Millisecond))
	err := runner.Run(t.Context(), lakta.Task{}, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	testza.AssertErrorIs(t, err, context.DeadlineExceeded)
}

func TestNewRequestID_IsAUniqueUUIDv7(t *testing.T) {
	t.Parallel()

	v7 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	first, second := lakta.NewRequestID(), lakta.NewRequestID()
	testza.AssertTrue(t, v7.MatchString(first), first)
	testza.AssertNotEqual(t, first, second)
}

func TestClientSlots_BuildInDeclaredOrder(t *testing.T) {
	t.Parallel()

	var slots lakta.ClientSlots
	slots.Append(lakta.ClientSlotAuth, lakta.NewConstructor(func() string { return "auth" }))
	slots.SetDefault(lakta.ClientSlotTelemetry, lakta.NewConstructor(func() string { return "telemetry" }))
	slots.Append(lakta.ClientSlotResilience, lakta.NewConstructor(func() string { return "resilience" }))
	slots.Require(lakta.ClientSlotDeadline)

	_, err := slots.Build(lakta.NewContext(t.Context()))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "deadline")

	slots.Append(lakta.ClientSlotDeadline, lakta.NewConstructor(func() string { return "deadline" }))
	values, err := slots.Build(lakta.NewContext(t.Context()))
	testza.AssertNil(t, err)

	names := make([]string, 0, len(values))
	for _, v := range values {
		names = append(names, v.Slot.String()+"="+v.Value.(string)) //nolint:forcetypeassert // the constructors above return strings
	}
	testza.AssertEqual(t, []string{"telemetry=telemetry", "resilience=resilience", "deadline=deadline", "auth=auth"}, names)
}
