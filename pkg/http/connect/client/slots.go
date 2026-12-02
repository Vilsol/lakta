package connectclient

import (
	"context"
	"reflect"

	"connectrpc.com/connect"
	"connectrpc.com/otelconnect"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// WithSlot appends to a slot of the client pipeline, after the slot's built-in
// and anything appended before; several entries in one slot run in that order.
// Slots run outer to inner in the order lakta.ClientSlot declares, whatever
// order the options are written in. v is a connect.Interceptor or a
// constructor function: its parameters, besides an optional context.Context,
// are resolved from DI at Init, and its result is the connect.Interceptor,
// optionally followed by an error:
//
//	connectclient.WithSlot(lakta.ClientSlotResilience, resconnect.NewClient("upstream"))
//
// A nil v or a nil interceptor adds nothing.
func WithSlot(slot lakta.ClientSlot, v any) Option {
	constructor := lakta.ConstructorFor[connect.Interceptor]("connectclient.WithSlot", v)

	return func(c *Config) { c.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's built-in and everything appended to it so far
// and uses vs instead (each as for WithSlot); with no values the slot is empty.
//
//	connectclient.ReplaceSlot(lakta.ClientSlotErrorMapping) // hand downstream errors to the caller as they are
func ReplaceSlot(slot lakta.ClientSlot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[connect.Interceptor]("connectclient.ReplaceSlot", v))
	}

	return func(c *Config) { c.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots makes Init fail when a listed slot has no interceptor.
func WithRequiredSlots(slots ...lakta.ClientSlot) Option {
	return func(c *Config) { c.Slots.Require(slots...) }
}

func defaultSlots() lakta.ClientSlots {
	var slots lakta.ClientSlots

	slots.SetDefault(lakta.ClientSlotTelemetry, lakta.NewConstructor(newTelemetry))
	slots.SetDefault(lakta.ClientSlotRequestID, lakta.NewConstructor(newRequestID))
	slots.SetDefault(lakta.ClientSlotErrorMapping, lakta.NewConstructor(newErrorMapping))
	slots.SetDefault(lakta.ClientSlotDeadline, lakta.NewConstructor(newDeadline, reflect.TypeFor[*Config]()))
	slots.SetDefault(lakta.ClientSlotAuth, lakta.NewConstructor(newCredentials, reflect.TypeFor[*Client]()))

	return slots
}

func newTelemetry() (*otelconnect.Interceptor, error) {
	ic, err := otelconnect.NewInterceptor()
	return ic, oops.Wrapf(err, "failed to build otelconnect interceptor")
}

func newRequestID() headerInterceptor {
	return headerInterceptor{name: connectmod.RequestIDHeader, value: lakta.RequestID}
}

func newClientIP() headerInterceptor {
	return headerInterceptor{name: connectmod.ClientIPHeader, value: func(ctx context.Context) string {
		addr, ok := connectmod.ClientIP(ctx)
		if !ok {
			return ""
		}
		return addr.String()
	}}
}

func newErrorMapping() errorMappingInterceptor { return errorMappingInterceptor{} }

// newDeadline leaves the slot empty when there is no cap to apply.
func newDeadline(c *Config) connect.Interceptor { //nolint:ireturn // a slot holds the interface
	if c.MaxDeadline <= 0 {
		return nil
	}
	return deadlineInterceptor{maxDeadline: c.MaxDeadline}
}

func newCredentials(c *Client) credentialsInterceptor { return credentialsInterceptor{c: c} }

// chain builds every slot, outer to inner, into the client interceptor chain.
// Slot constructors with DI parameters need the injector in ctx.
func (c *Config) chain(ctx context.Context, client *Client) ([]connect.Interceptor, error) {
	values, err := c.Slots.Build(ctx, c, client)
	if err != nil {
		return nil, oops.Wrapf(err, "connectclient: build client pipeline")
	}

	// Forwarding the verified client IP is a fixed step and not a slot: no
	// client slot names it, and it is the downstream that decides whether to
	// believe the header (its trusted_ip_callers).
	ics := append(make([]connect.Interceptor, 0, len(values)+1), newClientIP())

	for _, v := range values {
		ic, ok := lakta.As[connect.Interceptor](v.Value)
		if !ok {
			return nil, oops.With("slot", v.Slot.String()).Errorf("%T in the %s slot is not a connect.Interceptor", v.Value, v.Slot)
		}
		ics = append(ics, ic)
	}

	return ics, nil
}
