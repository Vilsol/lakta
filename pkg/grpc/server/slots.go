package grpcserver

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	"github.com/Vilsol/lakta/pkg/lakta"
	valgrpc "github.com/Vilsol/lakta/pkg/validation/grpc"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/tap"
)

// Slot names a position in the server's interceptor pipeline. Slots run outer
// to inner in the order below whatever order the options were written in.
type Slot = lakta.Slot

// Pipeline slots, outer to inner, and what each holds by default.
const (
	// SlotTelemetry holds the OpenTelemetry instrumentation. On gRPC that is a
	// stats.Handler rather than an interceptor, so this slot alone also accepts
	// a stats.Handler (or a constructor of one); the default is
	// otelgrpc.NewServerHandler(). A stats handler observes the whole RPC from
	// the transport, outside every interceptor.
	SlotTelemetry = lakta.SlotTelemetry
	// SlotRequestID takes the request ID from the x-request-id metadata when it
	// is a UUID or ULID and generates a ULID otherwise, records it with
	// lakta.WithRequestID and returns it in the response headers.
	SlotRequestID = lakta.SlotRequestID
	// SlotAccessLog logs each finished call with its procedure, code and
	// duration_ms, except calls to the module's own health service.
	SlotAccessLog = lakta.SlotAccessLog
	// SlotErrorBoundary renders errors from further in as a gRPC status (errgrpc).
	SlotErrorBoundary = lakta.SlotErrorBoundary
	// SlotRecovery turns a panic into an error carrying its value and stack,
	// which the boundary renders as INTERNAL and logs.
	SlotRecovery = lakta.SlotRecovery
	// SlotLimits is empty by default.
	SlotLimits = lakta.SlotLimits
	// SlotDeadline applies the default_deadline and max_deadline settings to
	// unary calls; with both at zero it does nothing.
	SlotDeadline = lakta.SlotDeadline
	// SlotAuth is empty by default. Every entry must cover both RPC kinds.
	SlotAuth = lakta.SlotAuth
	// SlotAuthz is empty by default. Every entry must cover both RPC kinds.
	SlotAuthz = lakta.SlotAuthz
	// SlotValidate runs protovalidate over request messages (valgrpc).
	SlotValidate = lakta.SlotValidate
	// SlotUser is the innermost slot; WithUnaryInterceptor and
	// WithStreamInterceptor append here.
	SlotUser = lakta.SlotUser
)

// Interceptors is one pipeline entry: the unary and stream halves of a single
// concern, kept together so neither kind of RPC is left out by accident. A nil
// half leaves that kind of RPC untouched by the entry.
type Interceptors struct {
	Unary  grpc.UnaryServerInterceptor
	Stream grpc.StreamServerInterceptor
}

// WithSlot appends an entry to a slot, after the slot's defaults and earlier
// entries (code-only). v is native to grpc-go, or a constructor of something
// that is:
//
//   - an Interceptors pair (any struct with the same two fields converts),
//   - a grpc.UnaryServerInterceptor or a grpc.StreamServerInterceptor alone,
//   - for SlotTelemetry, a stats.Handler,
//   - a function returning one of those, optionally followed by an error. Its
//     parameters, besides an optional context.Context, are resolved from DI at
//     Init, so the module providing them may be listed anywhere.
//
// A constructor returning nil adds nothing.
//
//	grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New())
//	grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New("api"))
//	grpcserver.WithSlot(grpcserver.SlotAuthz, func(rules *Rules) grpcserver.Interceptors {
//		return grpcserver.Interceptors{Unary: rules.Unary, Stream: rules.Stream}
//	})
//
// An entry in SlotAuth or SlotAuthz that covers only one kind of RPC fails
// Init: the other kind would reach the handler unchecked.
func WithSlot(slot Slot, v any) Option {
	constructor := slotConstructor("grpcserver.WithSlot", slot, v)
	return func(m *Config) { m.Slots.Append(slot, constructor) }
}

// ReplaceSlot discards a slot's defaults and earlier entries and uses vs
// instead (code-only); with no values the slot is left empty. It takes what
// WithSlot takes.
//
//	grpcserver.ReplaceSlot(grpcserver.SlotValidate) // no request validation
func ReplaceSlot(slot Slot, vs ...any) Option {
	constructors := make([]lakta.Constructor, 0, len(vs))
	for _, v := range vs {
		constructors = append(constructors, slotConstructor("grpcserver.ReplaceSlot", slot, v))
	}

	return func(m *Config) { m.Slots.Replace(slot, constructors...) }
}

// WithRequiredSlots fails Init unless each of the slots covers both unary and
// streaming RPCs (code-only). Use it for slots the service must not run
// without, typically SlotAuth.
func WithRequiredSlots(slots ...Slot) Option {
	return func(m *Config) {
		m.Slots.Require(slots...)
		m.requiredSlots = append(m.requiredSlots, slots...)
	}
}

// slotConstructor panics on anything a slot cannot hold: a wrong shape is a
// programming error visible at the call site, before anything starts.
func slotConstructor(option string, slot Slot, v any) lakta.Constructor {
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

	holds := "grpcserver.Interceptors, a unary or stream server interceptor"
	if slot == SlotTelemetry {
		holds += ", a stats.Handler"
	}

	panic(fmt.Sprintf("%s: %T is neither something the %s slot holds (%s) nor a constructor returning one", option, v, slot, holds))
}

// entryConstructor picks the conversion for an entry of type t, or returns nil
// when the slot cannot hold a t.
func entryConstructor(slot Slot, t reflect.Type) func(option string, v any) lakta.Constructor {
	switch {
	case t.ConvertibleTo(reflect.TypeFor[Interceptors]()):
		return lakta.ConstructorFor[Interceptors]
	case t.ConvertibleTo(reflect.TypeFor[grpc.UnaryServerInterceptor]()):
		return lakta.ConstructorFor[grpc.UnaryServerInterceptor]
	case t.ConvertibleTo(reflect.TypeFor[grpc.StreamServerInterceptor]()):
		return lakta.ConstructorFor[grpc.StreamServerInterceptor]
	case slot == SlotTelemetry && t.Implements(reflect.TypeFor[stats.Handler]()):
		return lakta.ConstructorFor[stats.Handler]
	default:
		return nil
	}
}

func defaultSlots() lakta.Slots {
	const option = "grpcserver defaults"

	var slots lakta.Slots
	slots.SetDefault(SlotTelemetry, lakta.NewConstructor(telemetryHandler))
	slots.SetDefault(SlotRequestID, lakta.NewConstructor(requestIDInterceptors))
	slots.SetDefault(SlotAccessLog, lakta.NewConstructor(accessLogInterceptors, reflect.TypeFor[*Config]()))
	slots.SetDefault(SlotErrorBoundary, slotConstructor(option, SlotErrorBoundary, errgrpc.New()))
	slots.SetDefault(SlotRecovery, lakta.NewConstructor(recoveryInterceptors))
	slots.SetDefault(SlotDeadline, lakta.NewConstructor(deadlineInterceptors, reflect.TypeFor[*Config]()))
	slots.SetDefault(SlotValidate, slotConstructor(option, SlotValidate, valgrpc.New()))

	return slots
}

func telemetryHandler() stats.Handler { //nolint:ireturn // the slot holds the interface
	return otelgrpc.NewServerHandler()
}

func recoveryInterceptors() Interceptors {
	// The panic value is formatted, not wrapped: a panic with an AppError is
	// still a crash, and must not be answered as that AppError. The boundary
	// renders an opaque INTERNAL and logs this error, stack included.
	handler := recovery.WithRecoveryHandler(func(p any) error {
		return oops.Errorf("panic in grpc handler: %v", p)
	})

	return Interceptors{
		Unary:  recovery.UnaryServerInterceptor(handler),
		Stream: recovery.StreamServerInterceptor(handler),
	}
}

// pipeline is the built slot chain, outer to inner.
type pipeline struct {
	unary  []grpc.UnaryServerInterceptor
	stream []grpc.StreamServerInterceptor
	stats  []stats.Handler
}

// buildPipeline builds every slot entry, outer to inner. Slot constructors
// with DI parameters need the injector in ctx; the built-ins that read
// settings take the Config.
func (c *Config) buildPipeline(ctx context.Context) (pipeline, error) {
	values, err := c.Slots.Build(ctx, c)
	if err != nil {
		return pipeline{}, oops.Wrapf(err, "failed to build grpc interceptor pipeline")
	}

	var (
		built         pipeline
		coversUnary   = make(map[Slot]bool)
		coversStreams = make(map[Slot]bool)
	)

	for _, value := range values {
		if handler, ok := value.Value.(stats.Handler); ok {
			built.stats = append(built.stats, handler)
			coversUnary[value.Slot], coversStreams[value.Slot] = true, true
			continue
		}

		entry := toInterceptors(value.Value)

		if err := checkSecurityEntry(value.Slot, entry); err != nil {
			return pipeline{}, err
		}

		if c.HealthCheck && exemptsHealth(value.Slot) {
			entry = skipForHealth(entry)
		}

		if entry.Unary != nil {
			built.unary = append(built.unary, entry.Unary)
			coversUnary[value.Slot] = true
		}
		if entry.Stream != nil {
			built.stream = append(built.stream, entry.Stream)
			coversStreams[value.Slot] = true
		}
	}

	var partial []string
	for _, slot := range c.requiredSlots {
		if (!coversUnary[slot] || !coversStreams[slot]) && !slices.Contains(partial, slot.String()) {
			partial = append(partial, slot.String())
		}
	}
	if len(partial) > 0 {
		return pipeline{}, oops.With("slots", partial).Errorf(
			"required pipeline slots do not cover both unary and streaming RPCs: %s", strings.Join(partial, ", "),
		)
	}

	return built, nil
}

// exemptsHealth names the slots the module's own health service bypasses, the
// same ones the fiber health route is registered ahead of: a probe carries no
// credentials and must never be shed or timed out.
func exemptsHealth(slot Slot) bool {
	return slot == SlotLimits || slot == SlotDeadline || slot == SlotAuth || slot == SlotAuthz
}

// skipForHealth wraps an entry so calls to the built-in health service go
// straight to the next interceptor.
func skipForHealth(entry Interceptors) Interceptors {
	// Built once: every call through an exempt slot asks.
	prefix := "/" + healthpb.Health_ServiceDesc.ServiceName + "/"
	isHealth := func(fullMethod string) bool { return strings.HasPrefix(fullMethod, prefix) }

	wrapped := Interceptors{}

	if unary := entry.Unary; unary != nil {
		wrapped.Unary = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if isHealth(info.FullMethod) {
				return handler(ctx, req)
			}
			return unary(ctx, req, info, handler)
		}
	}

	if stream := entry.Stream; stream != nil {
		wrapped.Stream = func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			if isHealth(info.FullMethod) {
				return handler(srv, ss)
			}
			return stream(srv, ss, info, handler)
		}
	}

	return wrapped
}

// checkSecurityEntry rejects an auth or authz entry with one half missing:
// the other kind of RPC would reach the handler unchecked.
func checkSecurityEntry(slot Slot, entry Interceptors) error {
	if (slot != SlotAuth && slot != SlotAuthz) || (entry.Unary == nil) == (entry.Stream == nil) {
		return nil
	}

	covered, open := "unary", "streaming"
	if entry.Unary == nil {
		covered, open = open, covered
	}

	return oops.With("slot", slot.String()).Errorf(
		"an entry in the %s slot covers only %s RPCs, which would leave %s RPCs unchecked: give it both halves as grpcserver.Interceptors",
		slot, covered, open,
	)
}

// toInterceptors normalizes a built entry; the option already checked it is
// one of the three shapes.
func toInterceptors(value any) Interceptors {
	if pair, ok := lakta.As[Interceptors](value); ok {
		return pair
	}
	if unary, ok := lakta.As[grpc.UnaryServerInterceptor](value); ok {
		return Interceptors{Unary: unary}
	}

	stream, _ := lakta.As[grpc.StreamServerInterceptor](value)

	return Interceptors{Stream: stream}
}

// tapHandle builds the tap handles and chains them, because grpc-go accepts
// only one; it returns nil when there are none.
func (c *Config) tapHandle(ctx context.Context) (tap.ServerInHandle, error) {
	handles := make([]tap.ServerInHandle, 0, len(c.TapHandles))

	for _, constructor := range c.TapHandles {
		values, err := constructor.Call(ctx)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to construct grpc tap handle")
		}

		if len(values) == 0 {
			continue
		}
		if handle, ok := lakta.As[tap.ServerInHandle](values[0]); ok && handle != nil {
			handles = append(handles, handle)
		}
	}

	if len(handles) == 0 {
		return nil, nil
	}

	return func(ctx context.Context, info *tap.Info) (context.Context, error) {
		for _, handle := range handles {
			var err error
			if ctx, err = handle(ctx, info); err != nil {
				return ctx, err
			}
		}
		return ctx, nil
	}, nil
}
