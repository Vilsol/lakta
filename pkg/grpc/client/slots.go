package grpcclient

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"
)

// Interceptors is one pipeline entry: the unary and stream halves of a single
// concern. A nil half leaves that kind of call untouched by the entry.
type Interceptors struct {
	Unary  grpc.UnaryClientInterceptor
	Stream grpc.StreamClientInterceptor
}

// WithSlot appends an entry to a slot of the client pipeline, after the slot's
// defaults and earlier entries (code-only). Slots run outer to inner in the
// order lakta.ClientSlot declares, whatever order the options are written in.
// v is native to grpc-go, or a constructor of something that is:
//
//   - an Interceptors pair (any struct with the same two fields converts),
//   - a grpc.UnaryClientInterceptor or a grpc.StreamClientInterceptor alone,
//   - for lakta.ClientSlotTelemetry, a stats.Handler,
//   - a function returning one of those, optionally followed by an error. Its
//     parameters, besides an optional context.Context, are resolved from DI at
//     Init, so the module providing them may be listed anywhere.
//
// A constructor returning nil adds nothing.
//
// grpc-go calls a stats.Handler from the transport, inside every interceptor,
// so it sees each attempt of a retried call rather than the call as a whole.
//
//	grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream"))
//	grpcclient.WithSlot(lakta.ClientSlotAuth, func(tokens *Tokens) grpc.UnaryClientInterceptor {
//		return tokens.Attach
//	})
func WithSlot(slot lakta.ClientSlot, v any) Option {
	constructor := slotConstructor("grpcclient.WithSlot", slot, v)
	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's defaults and earlier entries and uses vs
// instead (code-only); with no values the slot is left empty. It takes what
// WithSlot takes.
//
//	grpcclient.ReplaceSlot(lakta.ClientSlotRequestID)    // do not forward request IDs
//	grpcclient.ReplaceSlot(lakta.ClientSlotErrorMapping) // hand the callee's status to the caller as it is
func ReplaceSlot(slot lakta.ClientSlot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, slotConstructor("grpcclient.ReplaceSlot", slot, v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots fails Init when one of the slots ends up empty
// (code-only). Use it for slots the client must not run without, such as
// lakta.ClientSlotAuth.
func WithRequiredSlots(slots ...lakta.ClientSlot) Option {
	return func(m *Config) { m.Slots.Require(slots...) }
}

// slotConstructor panics on anything a slot cannot hold: a wrong shape is a
// programming error visible at the call site, before anything starts.
func slotConstructor(option string, slot lakta.ClientSlot, v any) lakta.Constructor {
	t := reflect.TypeOf(v)
	if t == nil {
		return lakta.ConstructorFor[Interceptors](option, v)
	}

	if build := entryConstructor(slot, t); build != nil {
		return build(option, v)
	}

	if t.Kind() == reflect.Func && t.NumOut() > 0 {
		if build := entryConstructor(slot, t.Out(0)); build != nil {
			return build(option, v)
		}
	}

	holds := "grpcclient.Interceptors, a unary or stream client interceptor"
	if slot == lakta.ClientSlotTelemetry {
		holds += ", a stats.Handler"
	}

	panic(fmt.Sprintf("%s: %T is neither something the %s slot holds (%s) nor a constructor returning one", option, v, slot, holds))
}

// entryConstructor picks the conversion for an entry of type t, or returns nil
// when the slot cannot hold a t.
func entryConstructor(slot lakta.ClientSlot, t reflect.Type) func(option string, v any) lakta.Constructor {
	switch {
	case t.ConvertibleTo(reflect.TypeFor[Interceptors]()):
		return lakta.ConstructorFor[Interceptors]
	case t.ConvertibleTo(reflect.TypeFor[grpc.UnaryClientInterceptor]()):
		return lakta.ConstructorFor[grpc.UnaryClientInterceptor]
	case t.ConvertibleTo(reflect.TypeFor[grpc.StreamClientInterceptor]()):
		return lakta.ConstructorFor[grpc.StreamClientInterceptor]
	case slot == lakta.ClientSlotTelemetry && t.Implements(reflect.TypeFor[stats.Handler]()):
		return lakta.ConstructorFor[stats.Handler]
	default:
		return nil
	}
}

func defaultSlots() lakta.ClientSlots {
	var slots lakta.ClientSlots
	slots.SetDefault(lakta.ClientSlotTelemetry, lakta.NewConstructor(telemetryHandler))
	slots.SetDefault(lakta.ClientSlotRequestID, lakta.NewConstructor(requestIDInterceptors))
	slots.SetDefault(lakta.ClientSlotErrorMapping, lakta.NewConstructor(errorMappingInterceptors))
	slots.SetDefault(lakta.ClientSlotDeadline, lakta.NewConstructor(deadlineInterceptor, reflect.TypeFor[*Config]()))

	return slots
}

func telemetryHandler() stats.Handler { //nolint:ireturn // the slot holds the interface
	return otelgrpc.NewClientHandler()
}

// deadlineInterceptor caps a unary call at max_deadline: it runs under the
// shorter of the caller's deadline and the cap. Streams are left alone: they
// are long-lived by design and bounded by the caller.
func deadlineInterceptor(c *Config) grpc.UnaryClientInterceptor {
	maxDeadline := c.MaxDeadline
	if maxDeadline <= 0 {
		return nil
	}

	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > maxDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, maxDeadline)
			defer cancel()
		}

		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// pipeline is the built slot chain, outer to inner.
type pipeline struct {
	unary  []grpc.UnaryClientInterceptor
	stream []grpc.StreamClientInterceptor
	stats  []stats.Handler
}

// buildPipeline builds every slot entry, outer to inner. Slot constructors
// with DI parameters need the injector in ctx; the built-ins that read
// settings take the Config.
func (c *Config) buildPipeline(ctx context.Context) (pipeline, error) {
	values, err := c.Slots.Build(ctx, c)
	if err != nil {
		return pipeline{}, oops.Wrapf(err, "failed to build grpc client interceptor pipeline")
	}

	var built pipeline

	for _, value := range values {
		if handler, ok := value.Value.(stats.Handler); ok {
			built.stats = append(built.stats, handler)
			continue
		}

		entry := toInterceptors(value.Value)
		if entry.Unary != nil {
			built.unary = append(built.unary, entry.Unary)
		}
		if entry.Stream != nil {
			built.stream = append(built.stream, entry.Stream)
		}
	}

	return built, nil
}

// toInterceptors normalizes a built entry; the option already checked it is
// one of the three shapes.
func toInterceptors(value any) Interceptors {
	if pair, ok := lakta.As[Interceptors](value); ok {
		return pair
	}
	if unary, ok := lakta.As[grpc.UnaryClientInterceptor](value); ok {
		return Interceptors{Unary: unary}
	}

	stream, _ := lakta.As[grpc.StreamClientInterceptor](value)

	return Interceptors{Stream: stream}
}
