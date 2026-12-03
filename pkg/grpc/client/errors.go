package grpcclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// errorMappingInterceptors turn the callee's failure into an
// *apperrors.DownstreamError, so that a handler returning it unchanged does
// not pass the callee's status on as its own answer. The status stays in the
// chain: status.Code and errors.As see it as before.
func errorMappingInterceptors() Interceptors {
	return Interceptors{Unary: errorMappingUnaryInterceptor, Stream: errorMappingStreamInterceptor}
}

func errorMappingUnaryInterceptor(
	ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
) error {
	return mapError(ctx, invoker(ctx, method, req, reply, cc, opts...))
}

func errorMappingStreamInterceptor( //nolint:ireturn // the signature of grpc.StreamClientInterceptor
	ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	stream, err := streamer(ctx, desc, cc, method, opts...)
	if err != nil {
		return nil, mapError(ctx, err)
	}

	// The caller's context, not the stream's: slots further in may have put
	// their own deadline on the latter.
	return &mappedStream{ClientStream: stream, mapErr: func(err error) error { return mapError(ctx, err) }}, nil
}

// mappedStream maps the errors of an established stream.
type mappedStream struct {
	grpc.ClientStream

	mapErr func(error) error
}

func (s *mappedStream) Header() (metadata.MD, error) {
	md, err := s.ClientStream.Header()
	return md, s.mapErr(err)
}

func (s *mappedStream) CloseSend() error { return s.mapErr(s.ClientStream.CloseSend()) }

func (s *mappedStream) SendMsg(m any) error { return s.mapErr(s.ClientStream.SendMsg(m)) }

func (s *mappedStream) RecvMsg(m any) error { return s.mapErr(s.ClientStream.RecvMsg(m)) }

// mapError decides whose failure err is. Only a status is the callee's (or the
// transport's on its behalf); io.EOF is how a stream ends.
func mapError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}

	// Rejected by a slot further in (a circuit breaker, a credentials
	// failure): already said in this service's own words.
	if _, own := errors.AsType[*apperrors.AppError](err); own {
		return err
	}

	if ctxErr := callerErr(ctx, status.Code(err) == codes.DeadlineExceeded); ctxErr != nil {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}

	st, ok := status.FromError(err)
	if !ok {
		return err
	}

	return downstream(st, err)
}

func downstream(st *status.Status, cause error) *apperrors.DownstreamError {
	down := apperrors.Downstream(apperrors.CodeFromGRPC(st.Code()), cause)
	down.Message = st.Message()

	for _, detail := range st.Details() {
		switch d := detail.(type) {
		case *errdetails.ErrorInfo:
			down.Domain = d.GetDomain()
			down.Meta = d.GetMetadata()
			down.Code, down.Reason = apperrors.CodeFromWire(st.Code(), d.GetReason())
		case *errdetails.BadRequest:
			for _, violation := range d.GetFieldViolations() {
				down.Fields = append(down.Fields, apperrors.FieldViolation{Field: violation.GetField(), Description: violation.GetDescription()})
			}
		}
	}

	return down
}

// deadlineSlack is how far ahead of the caller's deadline a callee may report
// it: the deadline travels with the call, and the callee's timer can fire a
// moment before the caller's own.
const deadlineSlack = 50 * time.Millisecond

// callerErr returns the caller's context error when the failure is the
// caller's own: it gave up, or its deadline passed. A deadline from
// max_deadline leaves the caller's context alive and well short of its own
// deadline, and is the callee being too slow.
func callerErr(ctx context.Context, deadlineExceeded bool) error {
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller together with the library's error
	}
	if deadline, ok := ctx.Deadline(); ok && deadlineExceeded && time.Until(deadline) < deadlineSlack {
		return context.DeadlineExceeded
	}

	return nil
}
