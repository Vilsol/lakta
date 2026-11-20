package connect

import (
	"context"
	"fmt"
	"maps"
	"reflect"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// Slot names a position in the server interceptor chain. Slots run outer to
// inner in declaration order, so an error raised in any slot below
// SlotErrorBoundary is rendered, logged and recorded once by the boundary.
type Slot int

// Interceptor slots, outer to inner.
const (
	SlotOtel Slot = iota
	SlotRequestID
	SlotAccessLog
	SlotErrorBoundary
	SlotRecovery
	SlotDeadline
	SlotAuth
	SlotAuthz
	SlotValidate
	SlotUser

	slotCount
)

// InterceptorFactory is the dependency-free form of a slot constructor. A nil
// interceptor leaves the slot empty; an error fails Init.
type InterceptorFactory func(ctx context.Context) (connect.Interceptor, error)

// WithSlot sets the factory for a slot, replacing the built-in one if any.
// factory is an InterceptorFactory or any constructor function: its parameters,
// besides an optional context.Context, are resolved from DI at Init, and its
// result is the connect.Interceptor, optionally followed by an error:
//
//	connect.WithSlot(connect.SlotAuthz, func(rules *Rules) connect.Interceptor {
//		return newAuthzInterceptor(rules)
//	})
//
// A nil factory or a nil interceptor leaves the slot empty.
// Security interceptors (SlotAuth, SlotAuthz) must implement both WrapUnary and
// WrapStreamingHandler; a connect.UnaryInterceptorFunc would leave streams open.
func WithSlot(slot Slot, factory any) Option {
	constructor := slotConstructor(factory)

	return func(m *Config) {
		if m.Slots == nil {
			m.Slots = make(map[Slot]lakta.Constructor)
		}
		m.Slots[slot] = constructor
	}
}

// slotConstructor panics on anything but a slot constructor: a wrong shape is a
// programming error visible at the call site, before anything starts.
func slotConstructor(factory any) lakta.Constructor {
	v := reflect.ValueOf(factory)
	if !v.IsValid() || (v.Kind() == reflect.Func && v.IsNil()) {
		return staticSlot(nil)
	}

	if v.Kind() == reflect.Func && !v.Type().IsVariadic() {
		constructor := lakta.NewConstructor(factory)
		if provides := constructor.Provides(); len(provides) == 1 && provides[0].Implements(reflect.TypeFor[connect.Interceptor]()) {
			return constructor
		}
	}

	panic(fmt.Sprintf("connect.WithSlot: %T is neither an InterceptorFactory nor a constructor returning a connect.Interceptor", factory))
}

func staticSlot(ic connect.Interceptor) lakta.Constructor {
	return lakta.NewConstructor(func() connect.Interceptor { return ic })
}

func (c *Config) defaultSlots() map[Slot]lakta.Constructor {
	return map[Slot]lakta.Constructor{
		SlotOtel:          lakta.NewConstructor(otelInterceptor),
		SlotRequestID:     staticSlot(requestIDInterceptor{}),
		SlotAccessLog:     staticSlot(accessLogInterceptor{}),
		SlotErrorBoundary: staticSlot(errorBoundaryInterceptor{}),
		SlotRecovery:      staticSlot(recoveryInterceptor{}),
		SlotDeadline:      staticSlot(deadlineInterceptor{defaultDeadline: c.DefaultDeadline, maxDeadline: c.MaxDeadline}),
		SlotValidate:      staticSlot(newValidationInterceptor()),
	}
}

// Interceptors builds the slot chain (outer to inner) plus the read limit as
// the []connect.HandlerOption every WithService registrar receives. Slot
// constructors with DI parameters need the injector in ctx.
func (c *Config) Interceptors(ctx context.Context) ([]connect.HandlerOption, error) {
	constructors := c.defaultSlots()
	maps.Copy(constructors, c.Slots)

	ics := make([]connect.Interceptor, 0, int(slotCount)+len(c.ExtraInterceptors))
	filled := make(map[Slot]bool, slotCount)
	for slot := range slotCount {
		constructor, ok := constructors[slot]
		if !ok {
			continue
		}
		values, err := constructor.Call(ctx)
		if err != nil {
			return nil, oops.With("slot", int(slot)).Wrapf(err, "failed to build interceptor")
		}
		// A nil interface result fails the assertion, leaving the slot empty.
		if ic, ok := values[0].(connect.Interceptor); ok {
			ics = append(ics, ic)
			filled[slot] = true
		}
	}
	for _, slot := range c.RequiredSlots {
		if !filled[slot] {
			return nil, oops.With("slot", int(slot)).Errorf("required interceptor slot is empty")
		}
	}
	ics = append(ics, c.ExtraInterceptors...)

	opts := []connect.HandlerOption{connect.WithInterceptors(ics...)}
	if c.ReadMaxBytes > 0 {
		opts = append(opts, connect.WithReadMaxBytes(c.ReadMaxBytes))
	}

	return opts, nil
}
