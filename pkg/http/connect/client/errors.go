package connectclient

import (
	"context"
	stderrors "errors"
	"fmt"
	"time"

	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
)

// mapError decides whose failure err is. Only a Connect error is the
// downstream's (or the transport's on its behalf), and it becomes an
// *apperrors.DownstreamError so that a handler returning it unchanged does not
// pass the downstream's answer on as its own. The Connect error stays in the
// chain: connect.CodeOf and errors.As see it as before.
func mapError(ctx context.Context, err error) error {
	// Rejected by a slot further in (a circuit breaker, the credentials):
	// already said in this service's own words.
	if _, own := stderrors.AsType[*apperrors.AppError](err); own {
		return err
	}

	if ctxErr := callerErr(ctx, connect.CodeOf(err) == connect.CodeDeadlineExceeded); ctxErr != nil {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}

	cerr, ok := stderrors.AsType[*connect.Error](err)
	if !ok {
		return err
	}

	return downstream(cerr, err)
}

func downstream(cerr *connect.Error, cause error) *apperrors.DownstreamError {
	// Connect and gRPC number their codes alike.
	wire := codes.Code(cerr.Code())

	down := apperrors.Downstream(apperrors.CodeFromGRPC(wire), cause)
	down.Message = cerr.Message()

	for _, detail := range cerr.Details() {
		value, err := detail.Value()
		if err != nil {
			continue
		}

		switch d := value.(type) {
		case *errdetails.ErrorInfo:
			down.Domain = d.GetDomain()
			down.Meta = d.GetMetadata()
			down.Code, down.Reason = apperrors.CodeFromWire(wire, d.GetReason())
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
