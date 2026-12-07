package grpcserver

import (
	"context"
	"maps"
	"slices"
	"strings"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	telemetryTransport = "grpc"

	// unknownProcedure names every call to a method no service declares.
	unknownProcedure = "(unknown)"

	attrRPCSystem     = "rpc.system"
	attrRPCService    = "rpc.service"
	attrRPCMethod     = "rpc.method"
	attrRPCStatusCode = "rpc.grpc.status_code"
)

// telemetryInterceptors trace and measure each call (pkg/telemetry). The
// error boundary further in reports what the caller is told and why; the
// status that comes back out is the fallback for a pipeline without one.
//
// Calls to the module's own health service are left out, as they are left out
// of the access log: probes arrive every few seconds. A health service the
// application registers itself is measured like any other.
func telemetryInterceptors(
	c *Config, tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (Interceptors, error) {
	server, err := telemetry.NewServer(telemetry.ProvidersFrom(tp, mp, propagator), telemetryTransport, c.Name)
	if err != nil {
		return Interceptors{}, oops.Wrapf(err, "failed to set up grpc server telemetry")
	}

	t := &serverTelemetry{
		server:     server,
		procedures: procedures(c.mounted()),
		unknown: &procedure{
			name: unknownProcedure, span: unknownProcedure,
			attrs: []attribute.KeyValue{attribute.String(attrRPCSystem, telemetryTransport)},
		},
		status: statusAttributes(),
	}

	entry := Interceptors{Unary: t.unary, Stream: t.stream}
	if c.HealthCheck {
		return skipForHealth(entry), nil
	}

	return entry, nil
}

type serverTelemetry struct {
	server     *telemetry.Server
	procedures map[string]*procedure
	unknown    *procedure
	status     [][]attribute.KeyValue
}

// procedure is what one method is traced and measured as, built once: the
// span name and attributes would be allocated per call otherwise.
type procedure struct {
	name  string
	span  string
	attrs []attribute.KeyValue
}

func procedures(services []MountedService) map[string]*procedure {
	known := make(map[string]*procedure)

	for _, service := range services {
		for _, fullMethod := range service.Procedures() {
			serviceName, method, _ := strings.Cut(fullMethod[1:], "/")
			known[fullMethod] = &procedure{
				name: fullMethod,
				span: fullMethod[1:],
				attrs: []attribute.KeyValue{
					attribute.String(attrRPCSystem, telemetryTransport),
					attribute.String(attrRPCService, serviceName),
					attribute.String(attrRPCMethod, method),
				},
			}
		}
	}

	return known
}

// statusAttributes holds rpc.grpc.status_code for every code grpc-go defines,
// built once: a variadic attribute is a slice allocated per call otherwise.
func statusAttributes() [][]attribute.KeyValue {
	attrs := make([][]attribute.KeyValue, codes.Unauthenticated+1)
	for code := range attrs {
		attrs[code] = []attribute.KeyValue{attribute.Int(attrRPCStatusCode, code)}
	}

	return attrs
}

func (t *serverTelemetry) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, call := t.start(ctx, info.FullMethod)

	// A panic that escapes the recovery slot is answered INTERNAL by the
	// module, outside this slot: the call must still end, or it would count
	// as active for ever.
	answered := false
	defer func() {
		if !answered {
			t.end(call, codes.Internal, nil)
		}
	}()

	resp, err := handler(ctx, req)
	answered = true
	t.end(call, wireCode(err), err)

	return resp, err
}

func (t *serverTelemetry) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, call := t.start(ss.Context(), info.FullMethod)

	answered := false
	defer func() {
		if !answered {
			t.end(call, codes.Internal, nil)
		}
	}()

	err := handler(srv, &contextServerStream{ServerStream: ss, ctx: ctx})
	answered = true
	t.end(call, wireCode(err), err)

	return err
}

func (t *serverTelemetry) start(ctx context.Context, fullMethod string) (context.Context, *telemetry.Call) {
	// A server with grpc.UnknownServiceHandler hands its stream interceptors
	// whatever method name a caller sent, which must not become a series each.
	p, ok := t.procedures[fullMethod]
	if !ok {
		p = t.unknown
	}

	return t.server.Start(ctx, p.name, p.span, incomingMetadata{ctx: ctx}, p.attrs...)
}

func (t *serverTelemetry) end(call *telemetry.Call, code codes.Code, err error) {
	if int(code) < len(t.status) {
		call.End(apperrors.CodeFromGRPC(code), err, t.status[code]...)
		return
	}

	call.End(apperrors.CodeFromGRPC(code), err, attribute.Int64(attrRPCStatusCode, int64(code)))
}

// wireCode is the status code grpc-go sends for what the pipeline returned.
func wireCode(err error) codes.Code {
	if st, ok := status.FromError(err); ok {
		return st.Code()
	}

	return status.FromContextError(err).Code()
}

// incomingMetadata reads the caller's trace context out of the request
// metadata one key at a time: metadata.FromIncomingContext copies all of it.
type incomingMetadata struct {
	ctx context.Context //nolint:containedctx // the request context the metadata is read from
}

func (c incomingMetadata) Get(key string) string {
	if values := metadata.ValueFromIncomingContext(c.ctx, key); len(values) > 0 {
		return values[0]
	}

	return ""
}

func (incomingMetadata) Set(string, string) {}

func (c incomingMetadata) Keys() []string {
	md, _ := metadata.FromIncomingContext(c.ctx)

	return slices.Collect(maps.Keys(md))
}
