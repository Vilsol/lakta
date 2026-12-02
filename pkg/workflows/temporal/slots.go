package temporal

import (
	"context"

	"github.com/Vilsol/lakta/pkg/lakta"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
)

// WithSlot appends an entry to a slot of the activity pipeline, after the
// slot's defaults and earlier entries (code-only). v is a lakta.TaskMiddleware
// or a constructor of one, whose parameters are resolved from DI at Init. Slots
// run outer to inner in the order lakta.Slot declares, whatever order the
// options were written in.
//
//	temporal.WithSlot(lakta.SlotUser, Audit)
//	temporal.WithSlot(lakta.SlotErrorBoundary, lakta.TaskFailureLog())
//
// Only activities run through the pipeline. Workflow code is replayed and must
// be deterministic, so middleware that logs, measures time or calls out cannot
// run around it; intercept workflows with WithWorkerInterceptor instead.
//
// It panics if v is neither.
func WithSlot(slot lakta.Slot, v any) Option {
	constructor := lakta.ConstructorFor[lakta.TaskMiddleware]("temporal.WithSlot", v)
	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's defaults and earlier entries and uses vs
// instead (code-only); with no values the slot is left empty. It takes what
// WithSlot takes.
//
//	temporal.ReplaceSlot(lakta.SlotRequestID) // activities get no request ID
func ReplaceSlot(slot lakta.Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[lakta.TaskMiddleware]("temporal.ReplaceSlot", v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots fails Init when any of the slots ends up empty (code-only).
func WithRequiredSlots(slots ...lakta.Slot) Option {
	return func(m *Config) { m.Slots.Require(slots...) }
}

// defaultSlots fills only the request ID. The rest of lakta.DefaultTaskSlots
// would repeat the Temporal worker, which logs a failed activity with its cause
// and recovers a panic into its own PanicError; activity timeouts bound the run.
func defaultSlots() lakta.Slots {
	var slots lakta.Slots
	slots.SetDefault(lakta.SlotRequestID, lakta.NewConstructor(lakta.TaskRequestID))

	return slots
}

// activityPipeline runs every activity through the task pipeline. It leaves
// workflows to the embedded base, which passes them on untouched.
type activityPipeline struct {
	interceptor.WorkerInterceptorBase

	runner   lakta.TaskRunner
	instance string
}

//nolint:ireturn // the interceptor.WorkerInterceptor signature
func (p *activityPipeline) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	inbound := &activityInbound{pipeline: p}
	inbound.Next = next

	return inbound
}

type activityInbound struct {
	interceptor.ActivityInboundInterceptorBase

	pipeline *activityPipeline
}

func (a *activityInbound) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	task := lakta.Task{Kind: lakta.TaskActivity, Name: activity.GetInfo(ctx).ActivityType.Name, Instance: a.pipeline.instance}

	var result any
	err := a.pipeline.runner.Run(ctx, task, func(ctx context.Context) error {
		var err error
		result, err = a.Next.ExecuteActivity(ctx, in)

		return err //nolint:wrapcheck // Temporal reads the activity's own error: its type decides retries
	})

	return result, err //nolint:wrapcheck // as above
}
