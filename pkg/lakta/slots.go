package lakta

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// Slot names a position in a server's request pipeline. Every server
// transport runs its slots outer to inner in the order declared here, so the
// order never depends on the order options were written in, and an error
// raised in any slot inside SlotErrorBoundary is rendered once by the boundary.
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

	slotCount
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

// Slots is a server pipeline: for each slot, the constructors of what runs
// there, in order. A transport seeds it with its built-in defaults; options
// append to a slot or replace it. The zero value is ready to use.
type Slots struct { //nolint:recvcheck // mutators need a pointer; reads take a value so a Slots held by value stays readable
	defaults map[Slot][]Constructor
	added    map[Slot][]Constructor
	replaced map[Slot]bool
	required []Slot
}

// SetDefault sets what a slot holds unless it is replaced. Transports call it
// for their built-ins.
func (s *Slots) SetDefault(slot Slot, constructors ...Constructor) {
	if s.defaults == nil {
		s.defaults = make(map[Slot][]Constructor)
	}
	s.defaults[slot] = constructors
}

// Append adds a constructor to a slot, after the slot's defaults and anything
// appended before it. Several entries in one slot run in that order.
func (s *Slots) Append(slot Slot, constructor Constructor) {
	if s.added == nil {
		s.added = make(map[Slot][]Constructor)
	}
	s.added[slot] = append(s.added[slot], constructor)
}

// Replace discards a slot's defaults and everything appended so far and puts
// the given constructors there instead; with none, the slot is left empty.
func (s *Slots) Replace(slot Slot, constructors ...Constructor) {
	if s.added == nil {
		s.added = make(map[Slot][]Constructor)
	}
	if s.replaced == nil {
		s.replaced = make(map[Slot]bool)
	}
	s.replaced[slot] = true
	s.added[slot] = constructors
}

// Require makes Build fail when any of the slots ends up empty.
func (s *Slots) Require(slots ...Slot) {
	s.required = append(s.required, slots...)
}

// Required returns the slots that must end up filled, in the order given.
func (s Slots) Required() []Slot {
	return slices.Clone(s.required)
}

// At returns the constructors effective in a slot, in order.
func (s Slots) At(slot Slot) []Constructor {
	if s.replaced[slot] {
		return s.added[slot]
	}
	return append(slices.Clone(s.defaults[slot]), s.added[slot]...)
}

// Constructors returns every effective constructor, outer to inner; a module
// returns it from its Constructors method so their dependencies are declared.
func (s Slots) Constructors() []Constructor {
	perSlot := make([][]Constructor, 0, slotCount)
	for slot := range slotCount {
		perSlot = append(perSlot, s.At(slot))
	}
	return slices.Concat(perSlot...)
}

// SlotValue is one built pipeline entry.
type SlotValue struct {
	Slot  Slot
	Value any
}

// Build calls every effective constructor, outer to inner, passing supplied
// to those that declared supplied parameters, and returns the first result of
// each. A constructor that returns nothing or nil contributes no entry. Build
// fails when a required slot has no entry, naming the slot.
func (s Slots) Build(ctx context.Context, supplied ...any) ([]SlotValue, error) {
	var (
		values []SlotValue
		filled [slotCount]bool
	)

	for slot := range slotCount {
		for _, constructor := range s.At(slot) {
			results, err := constructor.Call(ctx, supplied...)
			if err != nil {
				return nil, oops.With("slot", slot.String()).Wrapf(err, "failed to build %s slot", slot)
			}
			if len(results) == 0 || isNil(results[0]) {
				continue
			}

			values = append(values, SlotValue{Slot: slot, Value: results[0]})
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
