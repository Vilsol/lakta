// Package errgrpc is the gRPC error boundary: it renders what handlers and
// inner interceptors return as a gRPC status with errdetails. The gRPC server
// module installs it in SlotErrorBoundary by default; New returns the
// constructor to put it there yourself:
//
//	grpcserver.ReplaceSlot(grpcserver.SlotErrorBoundary, errgrpc.New(errgrpc.WithMappers(mappers)))
//
// UnaryServerInterceptor and StreamServerInterceptor are the same boundary for
// a plain grpc.Server.
//
// The rules are those of every lakta transport, first match wins:
//
//   - an *errors.AppError anywhere in the chain is the answer: its code,
//     message, reason, domain, metadata and field violations are rendered;
//   - a gRPC status that is the returned error itself (status.Error, a
//     limiter's ResourceExhausted) is returned unchanged. A status wrapped by
//     anything is some other call's failure, not this service's answer;
//   - anything else goes through the mappers and then errors.FromError: a
//     downstream failure is UNAVAILABLE or INTERNAL, a context deadline or
//     cancellation is DEADLINE_EXCEEDED or CANCELED, the rest is INTERNAL.
//
// An INTERNAL answer is sent as "internal error" and nothing else.
package errgrpc

import (
	"context"
	stderrors "errors"
	"log/slog"
	"net/http"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

// Interceptors is the unary and stream halves of the boundary. It is the same
// type as grpcserver.Interceptors, spelled out here so this package does not
// import the server module that imports it.
type Interceptors = struct {
	Unary  grpc.UnaryServerInterceptor
	Stream grpc.StreamServerInterceptor
}

type options struct {
	mappers    *apperrors.Mappers
	mappersSet bool
}

// Option configures the boundary.
type Option func(*options)

// WithMappers uses m instead of the *errors.Mappers from DI.
func WithMappers(m *apperrors.Mappers) Option {
	return func(o *options) {
		o.mappers = m
		o.mappersSet = true
	}
}

func newOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// New returns a constructor for grpcserver.WithSlot. It takes the app's
// *errors.Mappers from DI when one is provided; with WithMappers the
// constructor takes no parameters.
func New(opts ...Option) any {
	o := newOptions(opts)

	if o.mappersSet {
		return func() Interceptors { return boundary{mappers: o.mappers}.interceptors() }
	}

	return func(m lakta.Optional[*apperrors.Mappers]) Interceptors {
		mappers, _ := m.Get()
		return boundary{mappers: mappers}.interceptors()
	}
}

// UnaryServerInterceptor is the unary half of the boundary, for a plain grpc.Server.
func UnaryServerInterceptor(opts ...Option) grpc.UnaryServerInterceptor {
	return boundary{mappers: newOptions(opts).mappers}.interceptors().Unary
}

// StreamServerInterceptor is the stream half of the boundary, for a plain grpc.Server.
func StreamServerInterceptor(opts ...Option) grpc.StreamServerInterceptor {
	return boundary{mappers: newOptions(opts).mappers}.interceptors().Stream
}

type boundary struct {
	mappers *apperrors.Mappers
}

func (b boundary) interceptors() Interceptors {
	return Interceptors{
		Unary: func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			resp, err := handler(ctx, req)
			if err == nil {
				return resp, nil
			}
			return resp, b.render(ctx, info.FullMethod, err)
		},
		Stream: func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			err := handler(srv, ss)
			if err == nil {
				return nil
			}
			return b.render(ss.Context(), info.FullMethod, err)
		},
	}
}

// render is the one place a failed call is logged with its cause: what goes
// on the wire is opaque for INTERNAL, so the access log outside cannot do it.
func (b boundary) render(ctx context.Context, procedure string, err error) error {
	answer, rendered := b.answer(err)

	// The slots further out are handed the rendering, which for INTERNAL says
	// nothing: telemetry gets the code and the cause from here.
	lakta.ReportOutcome(ctx, string(answer.Code), err)

	level := slog.LevelWarn
	if answer.HTTP >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	slox.LogAttrs(ctx, level, "grpc call failed",
		slog.String("procedure", procedure),
		slog.String("code", CodeName(status.Code(rendered))),
		slog.String("error_code", string(answer.Code)),
		slog.Any("error", err))

	return rendered
}

// answer returns what the caller is told about err, as the AppError that
// describes it and as the status that goes on the wire.
func (b boundary) answer(err error) (*apperrors.AppError, error) {
	appErr, ok := stderrors.AsType[*apperrors.AppError](err)
	if !ok {
		// Only the returned error itself: a status under a wrap came from a
		// call this service made, and grpc-go would send the wrap text along.
		if _, native := err.(interface{ GRPCStatus() *status.Status }); native {
			return apperrors.New(apperrors.CodeFromGRPC(status.Code(err)), ""), err
		}

		appErr = b.mappers.FromError(err)
	}

	wire := appErr.Wire()

	return wire, toStatus(wire).Err() //nolint:wrapcheck // the status is the rendering
}

// toStatus builds a *status.Status from what AppError.Wire returned, attaching
// ErrorInfo and, when there are field violations, BadRequest.
func toStatus(e *apperrors.AppError) *status.Status {
	st := status.New(e.GRPC, e.Message)

	details := []protoadapt.MessageV1{
		&errdetails.ErrorInfo{Reason: e.ReasonOrCode(), Domain: e.Domain, Metadata: e.Meta},
	}
	if len(e.Fields) > 0 {
		violations := make([]*errdetails.BadRequest_FieldViolation, 0, len(e.Fields))
		for _, f := range e.Fields {
			violations = append(violations, &errdetails.BadRequest_FieldViolation{
				Field:       f.Field,
				Description: f.Description,
			})
		}
		details = append(details, &errdetails.BadRequest{FieldViolations: violations})
	}

	withDetails, err := st.WithDetails(details...)
	if err != nil {
		return st
	}
	return withDetails
}
