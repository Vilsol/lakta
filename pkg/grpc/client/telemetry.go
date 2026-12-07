package grpcclient

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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

	attrRPCSystem     = "rpc.system"
	attrRPCService    = "rpc.service"
	attrRPCMethod     = "rpc.method"
	attrRPCStatusCode = "rpc.grpc.status_code"
	attrServerAddress = "server.address"
	attrServerPort    = "server.port"
)

// telemetryInterceptors trace and measure each call (pkg/telemetry) and send
// the trace context to the callee. The slot is the outermost, so a call the
// resilience slot retries is one span and one measurement, and what is
// measured is the error the caller gets.
func telemetryInterceptors(
	c *Config, tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (Interceptors, error) {
	client, err := telemetry.NewClient(telemetry.ProvidersFrom(tp, mp, propagator), telemetryTransport, c.Name)
	if err != nil {
		return Interceptors{}, oops.Wrapf(err, "failed to set up grpc client telemetry")
	}

	t := &clientTelemetry{client: client, target: targetAttributes(c.Target), status: statusAttributes()}

	return Interceptors{Unary: t.unary, Stream: t.stream}, nil
}

type clientTelemetry struct {
	client *telemetry.Client
	target []attribute.KeyValue
	status [][]attribute.KeyValue
	// methods holds a *procedure per full method name: the span name and
	// attributes would be allocated per call otherwise.
	methods sync.Map
}

type procedure struct {
	span  string
	attrs []attribute.KeyValue
}

// targetAttributes names the callee by the configured target. The address the
// target resolves to is left out: it changes with every pod of the callee.
func targetAttributes(target string) []attribute.KeyValue {
	endpoint := target
	if _, rest, ok := strings.Cut(target, "://"); ok {
		// scheme://authority/endpoint
		_, endpoint, _ = strings.Cut(rest, "/")
	}

	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		host, port = endpoint, ""
	}
	if host == "" {
		return nil
	}

	attrs := []attribute.KeyValue{attribute.String(attrServerAddress, host)}
	if number, err := strconv.Atoi(port); err == nil {
		attrs = append(attrs, attribute.Int(attrServerPort, number))
	}

	return attrs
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

func (t *clientTelemetry) procedure(fullMethod string) *procedure {
	if cached, ok := t.methods.Load(fullMethod); ok {
		return cached.(*procedure) //nolint:forcetypeassert // only this function stores
	}

	span := strings.TrimPrefix(fullMethod, "/")
	service, method, _ := strings.Cut(span, "/")

	cached, _ := t.methods.LoadOrStore(fullMethod, &procedure{
		span: span,
		attrs: append([]attribute.KeyValue{
			attribute.String(attrRPCSystem, telemetryTransport),
			attribute.String(attrRPCService, service),
			attribute.String(attrRPCMethod, method),
		}, t.target...),
	})

	return cached.(*procedure) //nolint:forcetypeassert // only this function stores
}

func (t *clientTelemetry) unary(
	ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
) error {
	ctx, call := t.start(ctx, method)
	err := invoker(ctx, method, req, reply, cc, opts...)
	t.end(call, err)

	return err
}

func (t *clientTelemetry) stream( //nolint:ireturn // the signature of grpc.StreamClientInterceptor
	ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	ctx, call := t.start(ctx, method)

	stream, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		t.end(call, err)
		return nil, err
	}

	measured := &measuredStream{ClientStream: stream, serverStreams: desc.ServerStreams, end: func(err error) { t.end(call, err) }}
	// Cancelling the context is one of the ways grpc-go offers to be done with
	// a stream, and a caller who does that never reads the stream to its end.
	// Not the stream's own context: grpc-go cancels that one whenever the
	// stream finishes, a success included.
	measured.stop = context.AfterFunc(ctx, func() { measured.ended(ctx.Err()) })

	return measured, nil
}

func (t *clientTelemetry) start(ctx context.Context, fullMethod string) (context.Context, *telemetry.Call) {
	p := t.procedure(fullMethod)
	carrier := &outgoingMetadata{ctx: ctx}

	ctx, call := t.client.Start(ctx, fullMethod, p.span, carrier, p.attrs...)
	if carrier.md != nil {
		ctx = metadata.NewOutgoingContext(ctx, carrier.md)
	}

	return ctx, call
}

func (t *clientTelemetry) end(call *telemetry.Call, err error) {
	code := statusCode(err)
	if int(code) < len(t.status) {
		call.End(callCode(err), err, t.status[code]...)
		return
	}

	call.End(callCode(err), err, attribute.Int64(attrRPCStatusCode, int64(code)))
}

// callCode is the lakta.code of a finished call: the callee's answer when it
// failed there, else what this service made of the failure itself (its own
// deadline or cancellation, a rejection by a slot of this client).
func callCode(err error) apperrors.Code {
	if err == nil {
		return ""
	}
	if code := apperrors.DownstreamCode(err); code != "" {
		return code
	}
	// With the error mapping slot emptied the callee's status arrives as it is.
	if _, bare := err.(interface{ GRPCStatus() *status.Status }); bare { // only the error itself, as the error boundary reads one
		return apperrors.CodeFromGRPC(status.Code(err))
	}

	return apperrors.CodeOf(err)
}

// statusCode is the gRPC status code of a finished call. A call this client
// ended without the callee carries no status and gets the code of its error.
func statusCode(err error) codes.Code {
	if st, ok := status.FromError(err); ok {
		return st.Code()
	}

	return apperrors.FromError(err).GRPC
}

// measuredStream ends its call once, when the stream is over: grpc-go reports
// that through whichever method the caller happens to be in.
type measuredStream struct {
	grpc.ClientStream

	serverStreams bool
	done          atomic.Bool
	end           func(error)
	stop          func() bool
}

func (s *measuredStream) ended(err error) {
	if s.done.CompareAndSwap(false, true) {
		s.end(err)
	}
}

// finish is ended for the methods of the stream, which also give up waiting
// for the context.
func (s *measuredStream) finish(err error) {
	s.stop()
	s.ended(err)
}

func (s *measuredStream) Header() (metadata.MD, error) {
	md, err := s.ClientStream.Header()
	if err != nil {
		s.finish(err)
	}

	return md, err //nolint:wrapcheck // the stream's own error, passed on
}

func (s *measuredStream) SendMsg(m any) error {
	err := s.ClientStream.SendMsg(m)
	// io.EOF only says the stream is over; RecvMsg then tells how it ended.
	if err != nil && !errors.Is(err, io.EOF) {
		s.finish(err)
	}

	return err //nolint:wrapcheck // the stream's own error, passed on
}

func (s *measuredStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)

	switch {
	case errors.Is(err, io.EOF):
		s.finish(nil)
	case err != nil:
		s.finish(err)
	case !s.serverStreams:
		// The single response: grpc-go has read the status along with it.
		s.finish(nil)
	}

	return err //nolint:wrapcheck // the stream's own error, passed on
}

// outgoingMetadata writes the trace context into the call's outgoing metadata,
// next to what the caller put there. The metadata is copied only once there is
// something to write: without a tracer there is not.
type outgoingMetadata struct {
	ctx context.Context //nolint:containedctx // the call's context, whose metadata is extended
	md  metadata.MD
}

func (c *outgoingMetadata) load() metadata.MD {
	if c.md == nil {
		// A copy, so the caller's own metadata is left as it was.
		if c.md, _ = metadata.FromOutgoingContext(c.ctx); c.md == nil {
			c.md = metadata.MD{}
		}
	}

	return c.md
}

func (c *outgoingMetadata) Get(key string) string {
	if values := c.load().Get(key); len(values) > 0 {
		return values[0]
	}

	return ""
}

// Set replaces a value the caller set under the same key: a gateway that
// forwards its inbound metadata would otherwise send two trace contexts.
func (c *outgoingMetadata) Set(key, value string) { c.load().Set(key, value) }

func (c *outgoingMetadata) Keys() []string { return slices.Collect(maps.Keys(c.load())) }
