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
// An *errors.AppError is rendered from its code, message, metadata and field
// violations. An error that already is a gRPC status (status.Error, a
// limiter's ResourceExhausted) is returned unchanged. A context deadline or
// cancellation becomes DeadlineExceeded or Canceled. Anything else, including
// an oops error wrapping a status from a downstream call, goes through the
// mappers and is INTERNAL with an opaque message unless one recognises it.
package errgrpc

import (
	"context"
	stderrors "errors"
	"log/slog"

	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

const internalMessage = "internal error"

// Interceptors is the unary and stream halves of the boundary. It is the same
// type as grpcserver.Interceptors, spelled out here so this package does not
// import the server module that imports it.
type Interceptors = struct {
	Unary  grpc.UnaryServerInterceptor
	Stream grpc.StreamServerInterceptor
}

type options struct {
	mappers    *errpkg.Mappers
	mappersSet bool
}

// Option configures the boundary.
type Option func(*options)

// WithMappers uses m instead of the *errors.Mappers from DI.
func WithMappers(m *errpkg.Mappers) Option {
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

	return func(m lakta.Optional[*errpkg.Mappers]) Interceptors {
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
	mappers *errpkg.Mappers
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
	rendered := b.rendered(err)

	code := status.Code(rendered)
	level := slog.LevelWarn
	if serverClass(code) {
		level = slog.LevelError
	}
	slox.Log(ctx, level, "grpc call failed",
		slog.String("procedure", procedure),
		slog.String("code", CodeName(code)),
		slog.Any("error", err))

	return rendered
}

func (b boundary) rendered(err error) error {
	var appErr *errpkg.AppError
	_, isOops := oops.AsOops(err)

	switch {
	case stderrors.As(err, &appErr):
		// Rendered as it is, below.
	case stderrors.Is(err, context.DeadlineExceeded):
		appErr = errpkg.New(errpkg.CodeDeadlineExceeded, "deadline exceeded")
	case stderrors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled") //nolint:wrapcheck // the status is the rendering
	case !isOops && isStatus(err):
		// A status wrapped by oops is a downstream call's failure, not this
		// service's answer: it is classified like any other oops error.
		return err
	default:
		appErr = b.mappers.FromError(err)
	}

	return toStatus(appErr).Err() //nolint:wrapcheck // the status is the rendering
}

func isStatus(err error) bool {
	_, ok := status.FromError(err)
	return ok
}

func serverClass(code codes.Code) bool {
	switch code {
	case codes.Unknown, codes.Internal, codes.Unavailable, codes.DataLoss, codes.DeadlineExceeded, codes.Unimplemented:
		return true
	default:
		return false
	}
}

// toStatus builds a *status.Status from an *AppError, attaching ErrorInfo and
// (conditionally) BadRequest details. INTERNAL renders the opaque message.
func toStatus(e *errpkg.AppError) *status.Status {
	message := e.Message
	if e.Code == errpkg.CodeInternal {
		message = internalMessage
	}

	st := status.New(e.GRPC, message)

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
