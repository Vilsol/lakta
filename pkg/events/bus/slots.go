package bus

import (
	"reflect"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// WithSlot appends an entry to a slot of the pipeline every async delivery
// runs through, after the slot's defaults and earlier entries (code-only). v
// is a lakta.TaskMiddleware, or a constructor function returning one,
// optionally followed by an error: its parameters, besides an optional
// context.Context, are resolved from DI at Init.
//
//	bus.WithSlot(lakta.SlotUser, func(log *AuditLog) lakta.TaskMiddleware { return log.Task })
//
// A nil v, or a constructor returning nil, adds nothing.
func WithSlot(slot lakta.Slot, v any) Option {
	constructor := lakta.ConstructorFor[lakta.TaskMiddleware]("bus.WithSlot", v)

	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's defaults and earlier entries and uses vs
// instead, each as for WithSlot (code-only); with no values the slot is left
// empty.
//
//	bus.ReplaceSlot(lakta.SlotErrorBoundary) // failed handlers are not logged
func ReplaceSlot(slot lakta.Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[lakta.TaskMiddleware]("bus.ReplaceSlot", v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots fails Init when any of the slots ends up empty (code-only).
func WithRequiredSlots(slots ...lakta.Slot) Option {
	return func(m *Config) { m.Slots.Require(slots...) }
}

// defaultSlots adds telemetry to the shared task defaults and leaves the
// access log empty: deliveries are high-volume.
func defaultSlots() lakta.Slots {
	slots := lakta.DefaultTaskSlots()
	slots.SetDefault(lakta.SlotTelemetry, lakta.NewConstructor(taskTelemetry))
	slots.SetDefault(lakta.SlotDeadline, lakta.NewConstructor(defaultDeadline, reflect.TypeFor[*Config]()))

	return slots
}

// taskTelemetry measures each delivery and gives it a span in the publisher's
// trace: that span is live while the delivery runs, when the publisher's own
// has usually ended. The providers come from DI (the otel module) and fall back
// to the process-wide ones without it.
func taskTelemetry(
	tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (lakta.TaskMiddleware, error) {
	return telemetry.Task(telemetry.ProvidersFrom(tp, mp, propagator)) //nolint:wrapcheck // names the instrument
}

func defaultDeadline(c *Config) lakta.TaskMiddleware {
	return lakta.TaskDeadline(c.DefaultDeadline)
}
