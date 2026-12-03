package scheduler

import (
	"context"
	"errors"
	"reflect"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/sourcegraph/conc/panics"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// tracerName identifies this module's tracer.
const tracerName = "github.com/Vilsol/lakta/pkg/workers/scheduler"

// WithSlot appends an entry to a slot of the pipeline every job run goes
// through, after the slot's defaults and earlier entries (code-only). v is a
// lakta.TaskMiddleware, or a constructor function returning one, optionally
// followed by an error: its parameters, besides an optional context.Context,
// are resolved from DI at Init.
//
//	scheduler.WithSlot(lakta.SlotUser, func(log *AuditLog) lakta.TaskMiddleware { return log.Task })
//
// A nil v, or a constructor returning nil, adds nothing.
func WithSlot(slot lakta.Slot, v any) Option {
	constructor := lakta.ConstructorFor[lakta.TaskMiddleware]("scheduler.WithSlot", v)

	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's defaults and earlier entries and uses vs
// instead, each as for WithSlot (code-only); with no values the slot is left
// empty.
//
//	scheduler.ReplaceSlot(lakta.SlotAccessLog) // no log line per finished run
func ReplaceSlot(slot lakta.Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[lakta.TaskMiddleware]("scheduler.ReplaceSlot", v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots fails Init when any of the slots ends up empty (code-only).
func WithRequiredSlots(slots ...lakta.Slot) Option {
	return func(m *Config) { m.Slots.Require(slots...) }
}

// defaultSlots adds a span and a log line per run to the shared task
// defaults: jobs are few and named, and nothing else traces or logs a run.
func defaultSlots() lakta.Slots {
	slots := lakta.DefaultTaskSlots()
	slots.SetDefault(lakta.SlotTelemetry, lakta.NewConstructor(jobSpan))
	slots.SetDefault(lakta.SlotAccessLog, lakta.NewConstructor(lakta.TaskLog))
	slots.SetDefault(lakta.SlotDeadline, lakta.NewConstructor(defaultDeadline, reflect.TypeFor[*Config]()))

	return slots
}

// jobSpan wraps each run in a span. The otel module always provides a
// TracerProvider (noop when disabled); without the module there is nothing to
// record to, so the slot stays empty.
func jobSpan(tp lakta.Optional[oteltrace.TracerProvider]) lakta.TaskMiddleware {
	provider, ok := tp.Get()
	if !ok {
		return nil
	}

	tracer := provider.Tracer(tracerName)

	return func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
		ctx, span := tracer.Start(ctx, "scheduler.job",
			oteltrace.WithAttributes(attribute.String("job.name", task.Name), attribute.String(lakta.InstanceAttribute, task.Instance)))
		defer span.End()

		err := next(ctx)

		// The recovery slot further in has turned a panic into this error.
		_, panicked := errors.AsType[*panics.ErrRecovered](err)
		switch {
		case panicked:
			span.SetStatus(codes.Error, "panic")
		case err != nil:
			span.SetStatus(codes.Error, err.Error())
		}

		return err
	}
}

func defaultDeadline(c *Config) lakta.TaskMiddleware {
	return lakta.TaskDeadline(c.DefaultDeadline)
}
