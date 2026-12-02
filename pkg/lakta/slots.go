package lakta

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// Slot names a position in the pipeline around work a service is asked to do:
// a request on a server transport, or a background task (see TaskMiddleware).
// Slots run outer to inner in the order declared here, so the order never
// depends on the order options were written in, and an error raised in any
// slot inside SlotErrorBoundary is rendered once by the boundary.
type Slot int

// Pipeline slots, outer to inner.
const (
	// SlotTelemetry holds tracing and metrics instrumentation.
	SlotTelemetry Slot = iota
	// SlotRequestID assigns or propagates the request identifier.
	SlotRequestID
	// SlotAccessLog logs each finished request.
	SlotAccessLog
	// SlotErrorBoundary renders errors raised further in as the transport's error response.
	SlotErrorBoundary
	// SlotRecovery turns a panic further in into an error.
	SlotRecovery
	// SlotLimits holds load shedding, rate limits and other admission control.
	SlotLimits
	// SlotDeadline bounds how long the request may run.
	SlotDeadline
	// SlotAuth authenticates the caller.
	SlotAuth
	// SlotAuthz decides whether the authenticated caller may make this request.
	SlotAuthz
	// SlotValidate validates the request message.
	SlotValidate
	// SlotUser is the innermost position, for anything application-specific.
	SlotUser
)

// String returns the slot's name as used in errors and logs.
func (s Slot) String() string {
	names := [...]string{
		"telemetry", "request_id", "access_log", "error_boundary", "recovery",
		"limits", "deadline", "auth", "authz", "validate", "user",
	}
	if s < 0 || int(s) >= len(names) {
		return fmt.Sprintf("slot(%d)", int(s))
	}
	return names[s]
}

// SlotKind is a type whose values name the positions of one kind of pipeline,
// in order: Slot for what a service is asked to do, ClientSlot for the calls
// it makes.
type SlotKind interface {
	~int
	fmt.Stringer
}

// SlotsOf is a pipeline over slots of kind S: for each slot, the constructors
// of what runs there, in order. A module seeds it with its built-in defaults;
// options append to a slot or replace it. The zero value is ready to use.
type SlotsOf[S SlotKind] struct {
	defaults map[S][]Constructor
	added    map[S][]Constructor
	replaced map[S]bool
	required []S
}

// Slots is the pipeline of a server or of a module that runs background tasks.
type Slots = SlotsOf[Slot]

// SetDefault sets what a slot holds unless it is replaced. Transports call it
// for their built-ins.
func (s *SlotsOf[S]) SetDefault(slot S, constructors ...Constructor) {
	if s.defaults == nil {
		s.defaults = make(map[S][]Constructor)
	}
	s.defaults[slot] = constructors
}

// Append adds a constructor to a slot, after the slot's defaults and anything
// appended before it. Several entries in one slot run in that order.
func (s *SlotsOf[S]) Append(slot S, constructor Constructor) {
	if s.added == nil {
		s.added = make(map[S][]Constructor)
	}
	s.added[slot] = append(s.added[slot], constructor)
}

// Replace discards a slot's defaults and everything appended so far and puts
// the given constructors there instead; with none, the slot is left empty.
func (s *SlotsOf[S]) Replace(slot S, constructors ...Constructor) {
	if s.added == nil {
		s.added = make(map[S][]Constructor)
	}
	if s.replaced == nil {
		s.replaced = make(map[S]bool)
	}
	s.replaced[slot] = true
	s.added[slot] = constructors
}

// Require makes Build fail when any of the slots ends up empty.
func (s *SlotsOf[S]) Require(slots ...S) {
	s.required = append(s.required, slots...)
}

// Required returns the slots that must end up filled, in the order given.
func (s SlotsOf[S]) Required() []S {
	return slices.Clone(s.required)
}

// At returns the constructors effective in a slot, in order.
func (s SlotsOf[S]) At(slot S) []Constructor {
	if s.replaced[slot] {
		return s.added[slot]
	}
	return append(slices.Clone(s.defaults[slot]), s.added[slot]...)
}

// order returns the slots that hold anything, outer to inner.
func (s SlotsOf[S]) order() []S {
	var slots []S
	for _, held := range []map[S][]Constructor{s.defaults, s.added} {
		for slot := range held {
			if !slices.Contains(slots, slot) {
				slots = append(slots, slot)
			}
		}
	}
	slices.Sort(slots)

	return slots
}

// Constructors returns every effective constructor, outer to inner; a module
// returns it from its Constructors method so their dependencies are declared.
func (s SlotsOf[S]) Constructors() []Constructor {
	order := s.order()

	perSlot := make([][]Constructor, 0, len(order))
	for _, slot := range order {
		perSlot = append(perSlot, s.At(slot))
	}

	return slices.Concat(perSlot...)
}

// SlotValueOf is one built pipeline entry.
type SlotValueOf[S SlotKind] struct {
	Slot  S
	Value any
}

// SlotValue is one built entry of a Slots pipeline.
type SlotValue = SlotValueOf[Slot]

// Build calls every effective constructor, outer to inner, passing supplied
// to those that declared supplied parameters, and returns the first result of
// each. A constructor that returns nothing or nil contributes no entry. Build
// fails when a required slot has no entry, naming the slot.
func (s SlotsOf[S]) Build(ctx context.Context, supplied ...any) ([]SlotValueOf[S], error) {
	var values []SlotValueOf[S]
	filled := make(map[S]bool)

	for _, slot := range s.order() {
		for _, constructor := range s.At(slot) {
			results, err := constructor.Call(ctx, supplied...)
			if err != nil {
				return nil, oops.With("slot", slot.String()).Wrapf(err, "failed to build %s slot", slot)
			}
			if len(results) == 0 || isNil(results[0]) {
				continue
			}

			values = append(values, SlotValueOf[S]{Slot: slot, Value: results[0]})
			filled[slot] = true
		}
	}

	var missing []string
	for _, slot := range s.required {
		if !filled[slot] && !slices.Contains(missing, slot.String()) {
			missing = append(missing, slot.String())
		}
	}
	if len(missing) > 0 {
		return nil, oops.With("slots", missing).Errorf("required pipeline slots are empty: %s", strings.Join(missing, ", "))
	}

	return values, nil
}

// ConstructorFor turns v into a Constructor producing a T: v is either a ready
// T (anything convertible to it, such as a plain middleware function) or a
// constructor function whose first result converts to T. It panics on any
// other shape, naming option: that is a programming error visible at the call
// site, before anything starts. A nil v yields a constructor of nothing.
func ConstructorFor[T any](option string, v any) Constructor {
	want := reflect.TypeFor[T]()

	rv := reflect.ValueOf(v)
	if !rv.IsValid() || isNil(v) {
		return NewConstructor(func() {})
	}

	if rv.Type().ConvertibleTo(want) {
		ready, _ := rv.Convert(want).Interface().(T)
		return NewConstructor(func() T { return ready })
	}

	if rv.Kind() != reflect.Func || rv.Type().IsVariadic() {
		panic(fmt.Sprintf("%s: %T is neither a %v nor a constructor returning one", option, v, want))
	}

	constructor := NewConstructor(v)
	if provides := constructor.Provides(); len(provides) == 0 || !provides[0].ConvertibleTo(want) {
		panic(fmt.Sprintf("%s: %T is neither a %v nor a constructor returning one", option, v, want))
	}

	return constructor
}

// As converts a built slot value to T, for values produced through ConstructorFor[T].
func As[T any](value any) (T, bool) { //nolint:ireturn
	want := reflect.TypeFor[T]()

	rv := reflect.ValueOf(value)
	if !rv.IsValid() || !rv.Type().ConvertibleTo(want) {
		var zero T
		return zero, false
	}

	converted, ok := rv.Convert(want).Interface().(T)

	return converted, ok
}
