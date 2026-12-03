package httpclient

import (
	"context"
	"net/http"
	"reflect"
	"slices"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// Middleware is one pipeline entry: it returns a RoundTripper that does its
// part and hands the request to next. A RoundTripper must not modify the
// request it is given, so an entry that sets a header does so on a clone
// (req.Clone).
type Middleware func(next http.RoundTripper) http.RoundTripper

// RoundTripperFunc adapts a function to an http.RoundTripper.
type RoundTripperFunc func(req *http.Request) (*http.Response, error)

// RoundTrip calls f.
func (f RoundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// WithSlot appends to a slot, after the slot's built-in and anything appended
// before; several entries in one slot run in that order. v is a Middleware (any
// func(http.RoundTripper) http.RoundTripper converts) or a constructor function:
// its parameters, besides an optional context.Context, are resolved from DI at
// Init, and its result is the Middleware, optionally followed by an error:
//
//	httpclient.WithSlot(lakta.ClientSlotAuth, func(keys *Keys) httpclient.Middleware {
//		return keys.Sign
//	})
//
// A nil v or a nil Middleware adds nothing.
func WithSlot(slot lakta.ClientSlot, v any) Option {
	constructor := lakta.ConstructorFor[Middleware]("httpclient.WithSlot", v)

	return func(c *Config) { c.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's built-in and everything appended to it so far
// and uses vs instead (each as for WithSlot); with no values the slot is empty.
func ReplaceSlot(slot lakta.ClientSlot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, lakta.ConstructorFor[Middleware]("httpclient.ReplaceSlot", v))
	}

	return func(c *Config) { c.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots makes Init fail when a listed slot ends up empty.
func WithRequiredSlots(slots ...lakta.ClientSlot) Option {
	return func(c *Config) { c.Slots.Require(slots...) }
}

// defaultSlots uses named functions throughout: two default configs then hold
// the same constructors and compare equal.
func defaultSlots() lakta.ClientSlots {
	var slots lakta.ClientSlots

	slots.SetDefault(lakta.ClientSlotTelemetry, lakta.NewConstructor(newTelemetry, reflect.TypeFor[*Config]()))
	slots.SetDefault(lakta.ClientSlotRequestID, lakta.NewConstructor(newRequestID))
	slots.SetDefault(lakta.ClientSlotErrorMapping, lakta.NewConstructor(newErrorMapping))
	slots.SetDefault(lakta.ClientSlotDeadline, lakta.NewConstructor(newDeadline, reflect.TypeFor[*Config]()))

	return slots
}

// newTelemetry builds the otelhttp transport: a client span and the HTTP client
// metrics per request, and the trace context in the request headers. Without an
// otel module it uses the global providers.
func newTelemetry(c *Config, tp lakta.Optional[oteltrace.TracerProvider], mp lakta.Optional[otelmetric.MeterProvider]) Middleware {
	instance := attribute.String(lakta.InstanceAttribute, c.Name)
	opts := []otelhttp.Option{otelhttp.WithSpanOptions(oteltrace.WithAttributes(instance))}
	if p, ok := tp.Get(); ok {
		opts = append(opts, otelhttp.WithTracerProvider(p))
	}
	if p, ok := mp.Get(); ok {
		opts = append(opts, otelhttp.WithMeterProvider(p))
	}

	return func(next http.RoundTripper) http.RoundTripper {
		transport := otelhttp.NewTransport(next, opts...)

		return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			// otelhttp takes metric attributes from the labeler in the context.
			// The call gets one of its own: a labeler already there may be the
			// inbound request's, whose server metrics must not gain this attribute.
			labeler := &otelhttp.Labeler{}
			if outer, ok := otelhttp.LabelerFromContext(req.Context()); ok {
				labeler.Add(outer.Get()...)
			}
			labeler.Add(instance)

			return transport.RoundTrip(req.WithContext(otelhttp.ContextWithLabeler(req.Context(), labeler)))
		})
	}
}

func newRequestID() Middleware { return forwardRequestID }

func newErrorMapping() Middleware { return mapTransportFailure }

// newDeadline leaves the slot empty when there is no cap to apply.
func newDeadline(c *Config) Middleware {
	if c.MaxDeadline <= 0 {
		return nil
	}

	return func(next http.RoundTripper) http.RoundTripper { return capDeadline(c.MaxDeadline, next) }
}

// pipeline wraps base in every slot entry, the first entry of the outermost
// slot outermost. Slot constructors with DI parameters need the injector in ctx.
func (c *Config) pipeline(ctx context.Context, base http.RoundTripper) (http.RoundTripper, error) {
	values, err := c.Slots.Build(ctx, c)
	if err != nil {
		return nil, oops.Wrap(err)
	}

	rt := base
	for _, v := range slices.Backward(values) {
		mw, ok := lakta.As[Middleware](v.Value)
		if !ok {
			return nil, oops.With("slot", v.Slot.String()).Errorf("%T in the %s slot is not a httpclient.Middleware", v.Value, v.Slot)
		}
		if rt = mw(rt); rt == nil {
			return nil, oops.With("slot", v.Slot.String()).Errorf("a middleware in the %s slot returned a nil http.RoundTripper", v.Slot)
		}
	}

	return rt, nil
}
