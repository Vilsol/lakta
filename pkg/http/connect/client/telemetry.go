package connectclient

import (
	"context"
	stderrors "errors"
	"io"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	telemetryTransport = "connect"

	attrRPCSystem     = "rpc.system"
	attrRPCService    = "rpc.service"
	attrRPCMethod     = "rpc.method"
	attrRPCErrorCode  = "rpc.connect_rpc.error_code"
	attrServerAddress = "server.address"
	rpcSystemConnect  = "connect_rpc"
)

// telemetryInterceptor measures and traces every call, unary or streaming,
// under its procedure, and sends the trace context to the callee. It is the
// outermost slot: a call the resilience slot retries is one measurement.
type telemetryInterceptor struct {
	clientOnly

	client     *telemetry.Client
	propagator propagation.TextMapPropagator
	address    string
	// A client calls few procedures, and a call would otherwise build its
	// span name and attributes anew.
	procedures sync.Map // procedure -> *tracedProcedure
}

type tracedProcedure struct {
	span  string
	attrs []attribute.KeyValue
}

func newTelemetry(
	c *Config,
	tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (*telemetryInterceptor, error) {
	providers := telemetry.ProvidersFrom(tp, mp, propagator)

	client, err := telemetry.NewClient(providers, telemetryTransport, c.Name)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build connect client telemetry")
	}

	t := &telemetryInterceptor{client: client, propagator: providers.Propagator}
	if base, err := url.Parse(c.BaseURL); err == nil {
		t.address = base.Hostname()
	}

	return t, nil
}

func (t *telemetryInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		procedure := req.Spec().Procedure
		traced := t.traced(procedure)

		ctx, call := t.client.Start(ctx, procedure, traced.span, propagation.HeaderCarrier(req.Header()), traced.attrs...)
		resp, err := next(ctx, req)
		endCall(call, err)

		return resp, err
	}
}

func (t *telemetryInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		traced := t.traced(spec.Procedure)

		ctx, call := t.client.Start(ctx, spec.Procedure, traced.span, nil, traced.attrs...)
		conn := next(ctx, spec)
		// The request headers exist only once the conn does.
		t.propagator.Inject(ctx, propagation.HeaderCarrier(conn.RequestHeader()))

		return &tracedConn{StreamingClientConn: conn, call: call}
	}
}

func (t *telemetryInterceptor) traced(procedure string) *tracedProcedure {
	if cached, ok := t.procedures.Load(procedure); ok {
		return cached.(*tracedProcedure) //nolint:forcetypeassert // only this function stores
	}

	// "/pkg.Service/Method"
	span := strings.TrimPrefix(procedure, "/")
	service, method, _ := strings.Cut(span, "/")

	attrs := []attribute.KeyValue{
		attribute.String(attrRPCSystem, rpcSystemConnect),
		attribute.String(attrRPCService, service),
		attribute.String(attrRPCMethod, method),
	}
	if t.address != "" {
		attrs = append(attrs, attribute.String(attrServerAddress, t.address))
	}

	cached, _ := t.procedures.LoadOrStore(procedure, &tracedProcedure{span: span, attrs: attrs})

	return cached.(*tracedProcedure) //nolint:forcetypeassert // only this function stores
}

// endCall closes the call with the error its caller is handed: the callee's
// code for a downstream failure, else the code the error itself stands for.
func endCall(call *telemetry.Call, err error) {
	if err == nil {
		call.End("", nil)
		return
	}

	code := apperrors.DownstreamCode(err)
	if code == "" {
		code = apperrors.CodeOf(err)
	}

	// A call turned away by a slot of this client has no Connect code.
	if cerr, ok := stderrors.AsType[*connect.Error](err); ok {
		call.End(code, err, attribute.String(attrRPCErrorCode, cerr.Code().String()))
		return
	}

	call.End(code, err)
}

// tracedConn ends the call when the stream does: it is read to its end, it
// fails, or the caller closes it, whichever comes first.
type tracedConn struct {
	connect.StreamingClientConn

	call  *telemetry.Call
	ended atomic.Bool
}

func (c *tracedConn) end(err error) {
	if c.ended.CompareAndSwap(false, true) {
		endCall(c.call, err)
	}
}

func (c *tracedConn) Send(msg any) error {
	err := c.StreamingClientConn.Send(msg)
	// io.EOF says the callee stopped reading; Receive has the reason.
	if err != nil && !stderrors.Is(err, io.EOF) {
		c.end(err)
	}

	return err //nolint:wrapcheck // the conn's own error, mapped by the slot inside
}

func (c *tracedConn) Receive(msg any) error {
	err := c.StreamingClientConn.Receive(msg)
	switch {
	case err == nil:
	case stderrors.Is(err, io.EOF):
		c.end(nil)
	default:
		c.end(err)
	}

	return err //nolint:wrapcheck // the conn's own error, mapped by the slot inside
}

func (c *tracedConn) CloseResponse() error {
	err := c.StreamingClientConn.CloseResponse()
	c.end(err)

	return err //nolint:wrapcheck // the conn's own error, mapped by the slot inside
}
