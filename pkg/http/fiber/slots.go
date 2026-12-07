package fiberserver

import (
	"context"
	"reflect"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	valfiber "github.com/Vilsol/lakta/pkg/validation/fiber"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
)

// Slot names a position in the request pipeline. Slots run outer to inner in
// declaration order, whatever order the options were written in, and before
// any route a router registers.
type Slot = lakta.Slot

// Pipeline slots, outer to inner, and what each holds by default.
const (
	// SlotTelemetry measures and traces each request with lakta's own
	// instrumentation (pkg/telemetry), except requests to the module's own
	// health route.
	SlotTelemetry = lakta.SlotTelemetry
	// SlotRequestID takes the request ID from the X-Request-Id header when it is
	// a UUID or ULID and generates a ULID otherwise, records it with
	// lakta.WithRequestID and returns it in the response header.
	SlotRequestID = lakta.SlotRequestID
	// SlotAccessLog logs each finished request with its procedure
	// (METHOD /route/pattern), code (the HTTP status sent) and duration_ms,
	// except requests to the module's own health route.
	SlotAccessLog = lakta.SlotAccessLog
	// SlotErrorBoundary holds the problem+json error handler (errfiber).
	SlotErrorBoundary = lakta.SlotErrorBoundary
	// SlotRecovery turns a panic into an error carrying its value and stack,
	// which the error handler renders as INTERNAL.
	SlotRecovery = lakta.SlotRecovery
	// SlotLimits is empty by default.
	SlotLimits = lakta.SlotLimits
	// SlotDeadline puts the default_deadline setting on the request context;
	// at zero it holds nothing.
	SlotDeadline = lakta.SlotDeadline
	// SlotAuth is empty by default.
	SlotAuth = lakta.SlotAuth
	// SlotAuthz is empty by default.
	SlotAuthz = lakta.SlotAuthz
	// SlotValidate holds the struct validator behind c.Bind() (valfiber).
	SlotValidate = lakta.SlotValidate
	// SlotUser is the innermost slot, empty by default.
	SlotUser = lakta.SlotUser
)

// WithSlot appends to a slot, after the slot's built-in and anything appended
// before; several entries in one slot run in that order. v is a fiber.Handler
// middleware or a constructor function: its parameters, besides an optional
// context.Context, are resolved from DI at Init, and its result is the
// fiber.Handler, optionally followed by an error:
//
//	fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New())
//	fiberserver.WithSlot(fiberserver.SlotUser, func(flags *Flags) fiber.Handler {
//		return newFlagsMiddleware(flags)
//	})
//
// A nil v or a nil middleware adds nothing.
//
// Two slots hold something that is not middleware on fiber. SlotErrorBoundary
// holds the app's fiber.ErrorHandler and SlotValidate the fiber.StructValidator
// behind c.Bind(); each takes at most one, so set those with ReplaceSlot (or
// WithErrorHandler and WithStructValidator). Middleware given to either slot
// runs at that position like in any other. The error handler renders an error
// once it has left the whole pipeline, so middleware in any slot sees the
// error c.Next() returns, not the rendered response; the built-in access log
// writes the line of a failed request after the handler has rendered it.
func WithSlot(slot Slot, v any) Option {
	constructor := slotConstructor("fiberserver.WithSlot", slot, v)

	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's built-in and everything appended to it so far
// and uses vs instead (each as for WithSlot); with no values the slot is empty.
//
// For SlotErrorBoundary and SlotValidate a value may also be a
// fiber.ErrorHandler or a fiber.StructValidator, or a constructor returning
// one. Emptying those slots leaves fiber's own behaviour, its default error
// handler and no validation on c.Bind(), unless WithDefaults sets them: only
// with the slot emptied may the fiber.Config given there carry its own.
func ReplaceSlot(slot Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, slotConstructor("fiberserver.ReplaceSlot", slot, v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots makes Init fail, naming the slot, when a listed slot ends
// up empty. An error handler fills SlotErrorBoundary and a struct validator
// fills SlotValidate, so requiring those fails only once they were emptied.
func WithRequiredSlots(slots ...Slot) Option {
	return func(m *Config) { m.Slots.Require(slots...) }
}

// WithErrorHandler replaces the built-in problem+json error handler: it is
// ReplaceSlot(SlotErrorBoundary, h) for a ready handler. Use ReplaceSlot
// itself for a handler built from dependencies, and with no values to fall
// back to fiber's default error handler.
func WithErrorHandler(h fiber.ErrorHandler) Option {
	return ReplaceSlot(SlotErrorBoundary, h)
}

// WithStructValidator replaces the built-in struct validator c.Bind() invokes:
// it is ReplaceSlot(SlotValidate, v) for a ready validator. Use ReplaceSlot
// itself for a validator built from dependencies, and with no values to turn
// validation off.
func WithStructValidator(v fiber.StructValidator) Option {
	return ReplaceSlot(SlotValidate, v)
}

// slotConstructor types v by what the slot can hold; anything that is not the
// slot's own kind must be middleware.
func slotConstructor(option string, slot Slot, v any) lakta.Constructor {
	switch {
	case slot == SlotErrorBoundary && yields[fiber.ErrorHandler](v):
		return lakta.ConstructorFor[fiber.ErrorHandler](option, v)
	case slot == SlotValidate && yields[fiber.StructValidator](v):
		return lakta.ConstructorFor[fiber.StructValidator](option, v)
	default:
		return lakta.ConstructorFor[fiber.Handler](option, v)
	}
}

// yields reports whether v is a T or a function whose first result is one.
func yields[T any](v any) bool {
	t := reflect.TypeOf(v)
	if t == nil {
		return false
	}

	want := reflect.TypeFor[T]()

	return t.ConvertibleTo(want) || (t.Kind() == reflect.Func && t.NumOut() > 0 && t.Out(0).ConvertibleTo(want))
}

// defaultSlots uses named functions throughout: two default configs then hold
// the same constructors and compare equal.
func defaultSlots() lakta.Slots {
	var slots lakta.Slots

	slots.SetDefault(SlotTelemetry, lakta.NewConstructor(newTelemetry, reflect.TypeFor[*Config]()))
	slots.SetDefault(SlotRequestID, lakta.NewConstructor(newRequestID))
	slots.SetDefault(SlotAccessLog, lakta.NewConstructor(newAccessLog))
	slots.SetDefault(SlotErrorBoundary, lakta.NewConstructor(defaultErrorHandler))
	slots.SetDefault(SlotRecovery, lakta.NewConstructor(newRecovery))
	slots.SetDefault(SlotDeadline, lakta.NewConstructor(newDeadline, reflect.TypeFor[*Config]()))
	slots.SetDefault(SlotValidate, lakta.NewConstructor(defaultStructValidator))

	return slots
}

// newRecovery is not fiber's recover middleware, which returns the panic value
// itself when it is an error: a panic with an AppError would then be answered
// as that AppError. A panic is a crash whatever its value, so the value is
// formatted into an oops error, whose stack the error boundary logs.
func newRecovery() fiber.Handler {
	return func(c fiber.Ctx) (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = oops.Errorf("panic in http handler: %v", p)
			}
		}()

		return c.Next()
	}
}

func defaultErrorHandler(mappers lakta.Optional[*apperrors.Mappers]) fiber.ErrorHandler {
	m, _ := mappers.Get()
	return errfiber.ErrorHandler(errfiber.WithMappers(m))
}

func defaultStructValidator() fiber.StructValidator { //nolint:ireturn // fiber.Config takes the interface
	return valfiber.New()
}

// pipeline is the built slots, split by how fiber takes them.
type pipeline struct {
	errorHandler    fiber.ErrorHandler
	structValidator fiber.StructValidator

	// outer is the middleware up to SlotRecovery, inner the rest; the health
	// route sits between them.
	outer, inner []fiber.Handler
}

// buildPipeline builds every slot, outer to inner. Slot constructors with DI
// parameters need the injector in ctx.
func (c *Config) buildPipeline(ctx context.Context) (pipeline, error) {
	values, err := c.Slots.Build(ctx, c)
	if err != nil {
		return pipeline{}, oops.Wrap(err)
	}

	var p pipeline
	for _, v := range values {
		if err = p.add(v); err != nil {
			return pipeline{}, err
		}
	}

	return p, nil
}

func (p *pipeline) add(v lakta.SlotValue) error {
	if h, ok := lakta.As[fiber.ErrorHandler](v.Value); ok && v.Slot == SlotErrorBoundary {
		if p.errorHandler != nil {
			return onlyOne(v.Slot, "fiber.ErrorHandler")
		}
		p.errorHandler = h

		return nil
	}

	if validator, ok := lakta.As[fiber.StructValidator](v.Value); ok && v.Slot == SlotValidate {
		if p.structValidator != nil {
			return onlyOne(v.Slot, "fiber.StructValidator")
		}
		p.structValidator = validator

		return nil
	}

	handler, ok := lakta.As[fiber.Handler](v.Value)
	if !ok {
		return oops.With("slot", v.Slot.String()).Errorf("%T in the %s slot is not a fiber.Handler", v.Value, v.Slot)
	}

	if v.Slot <= SlotRecovery {
		p.outer = append(p.outer, handler)
	} else {
		p.inner = append(p.inner, handler)
	}

	return nil
}

func onlyOne(slot Slot, kind string) error {
	return oops.With("slot", slot.String()).Errorf(
		"the %s slot holds more than one %s and fiber takes one: use ReplaceSlot instead of WithSlot to replace the built-in", slot, kind,
	)
}
