package connect

import (
	"context"
	"reflect"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"connectrpc.com/otelconnect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// Slot names a position in the server interceptor chain. Slots run outer to
// inner in declaration order, so an error raised in any slot below
// SlotErrorBoundary is rendered, logged and recorded once by the boundary.
type Slot = lakta.Slot

// Interceptor slots, outer to inner.
const (
	SlotTelemetry     = lakta.SlotTelemetry
	SlotRequestID     = lakta.SlotRequestID
	SlotAccessLog     = lakta.SlotAccessLog
	SlotErrorBoundary = lakta.SlotErrorBoundary
	SlotRecovery      = lakta.SlotRecovery
	SlotLimits        = lakta.SlotLimits
	SlotDeadline      = lakta.SlotDeadline
	SlotAuth          = lakta.SlotAuth
	SlotAuthz         = lakta.SlotAuthz
	SlotValidate      = lakta.SlotValidate
	SlotUser          = lakta.SlotUser
)

// InterceptorFactory is the dependency-free form of a slot constructor. A nil
// interceptor adds nothing to the slot; an error fails Init.
type InterceptorFactory func(ctx context.Context) (connect.Interceptor, error)

// WithSlot appends to a slot, after the slot's built-in and anything appended
// before; several entries in one slot run in that order. v is a
// connect.Interceptor or a constructor function: its parameters, besides an
// optional context.Context, are resolved from DI at Init, and its result is
// the connect.Interceptor, optionally followed by an error:
//
//	connect.WithSlot(connect.SlotAuthz, func(rules *Rules) connect.Interceptor {
//		return newAuthzInterceptor(rules)
//	})
//
// A nil v or a nil interceptor adds nothing.
// Security interceptors (SlotAuth, SlotAuthz) must wrap streaming handlers too;
// a connect.UnaryInterceptorFunc would leave streams open, so Init refuses it.
func WithSlot(slot Slot, v any) Option {
	constructor := lakta.ConstructorFor[connect.Interceptor]("connect.WithSlot", v)

	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's built-in and everything appended to it so far
// and uses vs instead (each as for WithSlot); with no values the slot is empty.
func ReplaceSlot(slot Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[connect.Interceptor]("connect.ReplaceSlot", v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots makes Init fail when a listed slot has no interceptor, and
// when anything is mounted outside the slot chain without saying so: a
// WithHandler entry (use WithUnprotectedHandler for a handler meant to be
// outside), a registrar whose path is not a protobuf service, or a registrar
// that did not pass its handler options on.
func WithRequiredSlots(slots ...Slot) Option {
	return func(m *Config) {
		m.Slots.Require(slots...)
		m.chainRequired = m.chainRequired || len(slots) > 0
	}
}

// WithInterceptors appends interceptors to SlotUser, the innermost position.
func WithInterceptors(interceptors ...connect.Interceptor) Option {
	return func(m *Config) {
		for _, ic := range interceptors {
			m.Slots.Append(SlotUser, lakta.ConstructorFor[connect.Interceptor]("connect.WithInterceptors", ic))
		}
	}
}

// defaultSlots uses named functions throughout: two default configs then hold
// the same constructors and compare equal.
func defaultSlots() lakta.Slots {
	var slots lakta.Slots

	slots.SetDefault(SlotTelemetry, lakta.NewConstructor(newTelemetry))
	slots.SetDefault(SlotRequestID, lakta.NewConstructor(newRequestID))
	slots.SetDefault(SlotAccessLog, lakta.NewConstructor(newAccessLog))
	slots.SetDefault(SlotErrorBoundary, lakta.NewConstructor(defaultErrorBoundary))
	slots.SetDefault(SlotRecovery, lakta.NewConstructor(newRecovery))
	slots.SetDefault(SlotDeadline, lakta.NewConstructor(newDeadline, reflect.TypeFor[*Config]()))
	slots.SetDefault(SlotValidate, lakta.NewConstructor(defaultValidation))

	return slots
}

// newTelemetry builds the otelconnect tracing/metrics interceptor. Remote span
// contexts are trusted: callers are authenticated peers, so their traces
// continue rather than start new roots.
func newTelemetry() (*otelconnect.Interceptor, error) {
	ic, err := otelconnect.NewInterceptor(otelconnect.WithTrustRemote())
	return ic, oops.Wrapf(err, "failed to build otelconnect interceptor")
}

func newRequestID() requestIDInterceptor { return requestIDInterceptor{} }

func newAccessLog() accessLogInterceptor { return accessLogInterceptor{} }

func newRecovery() recoveryInterceptor { return recoveryInterceptor{} }

func newDeadline(c *Config) deadlineInterceptor {
	return deadlineInterceptor{defaultDeadline: c.DefaultDeadline, maxDeadline: c.MaxDeadline}
}

func defaultErrorBoundary(mappers lakta.Optional[*apperrors.Mappers]) connect.Interceptor { //nolint:ireturn // a slot holds the interface
	m, _ := mappers.Get()
	return NewErrorBoundary(m)
}

func defaultValidation() (connect.Interceptor, error) { //nolint:ireturn // a slot holds the interface
	validator, err := protovalidate.New()
	if err != nil {
		return nil, oops.Wrapf(err, "failed to compile protovalidate validator")
	}
	return NewValidation(validator), nil
}

// chain builds every slot, outer to inner, into the server interceptor chain.
// Slot constructors with DI parameters need the injector in ctx.
func (c *Config) chain(ctx context.Context) ([]connect.Interceptor, error) {
	values, err := c.Slots.Build(ctx, c)
	if err != nil {
		return nil, oops.Wrap(err)
	}

	ics := make([]connect.Interceptor, 0, len(values))
	for _, v := range values {
		ic, ok := lakta.As[connect.Interceptor](v.Value)
		if !ok {
			return nil, oops.With("slot", v.Slot.String()).Errorf("%T in the %s slot is not a connect.Interceptor", v.Value, v.Slot)
		}
		if (v.Slot == SlotAuth || v.Slot == SlotAuthz) && !wrapsStreams(ic) {
			return nil, oops.With("slot", v.Slot.String()).Errorf(
				"%T in the %s slot does not wrap streaming handlers, so streaming RPCs would bypass it: "+
					"use an interceptor whose WrapStreamingHandler enforces it (a connect.UnaryInterceptorFunc covers unary RPCs only)",
				ic, v.Slot,
			)
		}
		ics = append(ics, ic)
	}

	return ics, nil
}

// wrapsStreams reports whether ic does anything to a streaming handler: an
// interceptor that leaves streams alone hands the handler back as it got it.
func wrapsStreams(ic connect.Interceptor) bool {
	probe := connect.StreamingHandlerFunc(func(context.Context, connect.StreamingHandlerConn) error { return nil })
	return reflect.ValueOf(ic.WrapStreamingHandler(probe)).Pointer() != reflect.ValueOf(probe).Pointer()
}

// Interceptors builds the slot chain (outer to inner) plus the read limit as
// the []connect.HandlerOption every WithService registrar receives. Slot
// constructors with DI parameters need the injector in ctx.
func (c *Config) Interceptors(ctx context.Context) ([]connect.HandlerOption, error) {
	ics, err := c.chain(ctx)
	if err != nil {
		return nil, err
	}

	return c.handlerOptions(ics), nil
}

func (c *Config) handlerOptions(ics []connect.Interceptor) []connect.HandlerOption {
	opts := []connect.HandlerOption{connect.WithInterceptors(ics...)}
	if c.ReadMaxBytes > 0 {
		opts = append(opts, connect.WithReadMaxBytes(c.ReadMaxBytes))
	}

	return opts
}

// appliedProbe is the outermost interceptor a registrar is handed. connect
// wraps a handler's interceptors when the handler is built, so a registrar that
// drops its options never reaches it.
type appliedProbe struct{ applied *bool }

func (p appliedProbe) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	*p.applied = true
	return next
}

func (appliedProbe) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (p appliedProbe) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	*p.applied = true
	return next
}
