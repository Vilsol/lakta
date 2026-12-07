package temporal

import (
	"context"
	"errors"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	sdktemporal "go.temporal.io/sdk/temporal"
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

// defaultSlots fills telemetry, the request ID and the error boundary. The rest
// of lakta.DefaultTaskSlots would repeat the Temporal worker, which logs a
// failed activity with its cause and recovers a panic into its own PanicError;
// activity timeouts bound the run.
func defaultSlots() lakta.Slots {
	var slots lakta.Slots
	slots.SetDefault(lakta.SlotTelemetry, lakta.NewConstructor(activityTelemetry))
	slots.SetDefault(lakta.SlotRequestID, lakta.NewConstructor(lakta.TaskRequestID))
	slots.SetDefault(lakta.SlotErrorBoundary, lakta.NewConstructor(retryByCode))

	return slots
}

// activityTelemetry measures each activity execution like every other lakta
// task. It starts no span: the SDK's tracing interceptor, outside the
// pipeline, already traces the execution.
func activityTelemetry(
	tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (lakta.TaskMiddleware, error) {
	return telemetry.Task(telemetry.ProvidersFrom(tp, mp, propagator), telemetry.WithoutSpan()) //nolint:wrapcheck // names the instrument
}

// retryByCode tells Temporal whether an activity's AppError is worth another
// attempt: a code that says the same call would fail again becomes a
// non-retryable application error, any other code a retryable one, and both
// carry the code as their type so a retry policy can name it. Errors without
// an AppError are left to the SDK, and so is an application error the activity
// built itself, which already says how it is retried.
func retryByCode() lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		err := next(ctx)

		var appErr *apperrors.AppError
		if !errors.As(err, &appErr) {
			return err
		}

		var explicit *sdktemporal.ApplicationError
		if errors.As(err, &explicit) {
			return err
		}

		return sdktemporal.NewApplicationErrorWithOptions(err.Error(), string(appErr.Code), sdktemporal.ApplicationErrorOptions{
			NonRetryable: permanent(appErr.Code),
			Cause:        err,
		})
	}
}

// permanent reports whether repeating the call cannot change the answer.
func permanent(code apperrors.Code) bool {
	switch code {
	case apperrors.CodeNotFound,
		apperrors.CodeInvalidArgument,
		apperrors.CodeValidation,
		apperrors.CodeAlreadyExists,
		apperrors.CodePermissionDenied,
		apperrors.CodeUnauthenticated,
		apperrors.CodeFailedPrecondition,
		apperrors.CodeUnimplemented:
		return true
	default: // any other code may succeed on a later attempt
		return false
	}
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

		return err //nolint:wrapcheck // Temporal reads the error the pipeline lets out: its type decides retries
	})

	return result, err //nolint:wrapcheck // as above
}
