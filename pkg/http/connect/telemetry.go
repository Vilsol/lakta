package connect

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
)

const (
	telemetryTransport = "connect"

	attrRPCSystem    = "rpc.system"
	attrRPCService   = "rpc.service"
	attrRPCMethod    = "rpc.method"
	attrRPCErrorCode = "rpc.connect_rpc.error_code"
	rpcSystemConnect = "connect_rpc"
)

// telemetryInterceptor measures and traces every call the slot chain serves,
// unary or streaming, under its procedure. The caller's trace is continued:
// callers are authenticated peers.
type telemetryInterceptor struct {
	server *telemetry.Server
	// A service has few procedures, and a request would otherwise build its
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
	server, err := telemetry.NewServer(telemetry.ProvidersFrom(tp, mp, propagator), telemetryTransport, c.Name)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build connect server telemetry")
	}

	return &telemetryInterceptor{server: server}, nil
}

func (t *telemetryInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, call := t.start(ctx, req.Spec().Procedure, req.Header())
		resp, err := next(ctx, req)
		endCall(call, err)

		return resp, err
	}
}

func (*telemetryInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (t *telemetryInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, call := t.start(ctx, conn.Spec().Procedure, conn.RequestHeader())
		err := next(ctx, conn)
		endCall(call, err)

		return err
	}
}

func (t *telemetryInterceptor) start(ctx context.Context, procedure string, header http.Header) (context.Context, *telemetry.Call) {
	traced := t.traced(procedure)
	return t.server.Start(ctx, procedure, traced.span, propagation.HeaderCarrier(header), traced.attrs...)
}

func (t *telemetryInterceptor) traced(procedure string) *tracedProcedure {
	if cached, ok := t.procedures.Load(procedure); ok {
		return cached.(*tracedProcedure) //nolint:forcetypeassert // only this function stores
	}

	// "/pkg.Service/Method"
	span := strings.TrimPrefix(procedure, "/")
	service, method, _ := strings.Cut(span, "/")

	cached, _ := t.procedures.LoadOrStore(procedure, &tracedProcedure{span: span, attrs: []attribute.KeyValue{
		attribute.String(attrRPCSystem, rpcSystemConnect),
		attribute.String(attrRPCService, service),
		attribute.String(attrRPCMethod, method),
	}})

	return cached.(*tracedProcedure) //nolint:forcetypeassert // only this function stores
}

// endCall closes the call with what the handler chain returned. The error
// boundary has reported what the caller is told and why; without a boundary
// in the chain the returned error's Connect code is what the caller is told.
func endCall(call *telemetry.Call, err error) {
	if err == nil {
		call.End("", nil)
		return
	}

	code := connect.CodeOf(err)
	// Connect and gRPC number their codes alike.
	call.End(apperrors.CodeFromGRPC(grpccodes.Code(code)), err, attribute.String(attrRPCErrorCode, code.String()))
}
