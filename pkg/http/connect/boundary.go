package connect

import (
	"context"
	stderrors "errors"
	"log/slog"
	"net/http"

	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	grpccodes "google.golang.org/grpc/codes"
)

// errorBoundaryInterceptor is the single place a failed call is rendered,
// logged and reported to the telemetry slot. Everything inner (recovery,
// limits, deadline, auth, authz, validation, handler) returns plain errors;
// the boundary decides what the caller is told, so no oops context, stack or
// cause leaks.
type errorBoundaryInterceptor struct {
	mappers *apperrors.Mappers
}

// NewErrorBoundary is the built-in of SlotErrorBoundary with the mappers of
// your choice instead of the *apperrors.Mappers from DI; nil means none. The
// rules are those of every lakta transport, first match wins: an AppError
// anywhere in the chain is the answer; a *connect.Error that is the returned
// error itself passes through unchanged; anything else is offered to the
// mappers and then to apperrors.FromError, which ends in an opaque INTERNAL.
//
//	connect.ReplaceSlot(connect.SlotErrorBoundary, connect.NewErrorBoundary(mappers))
func NewErrorBoundary(mappers *apperrors.Mappers) connect.Interceptor { //nolint:ireturn // connect.Interceptor is the library's composition unit
	return errorBoundaryInterceptor{mappers: mappers}
}

func (b errorBoundaryInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		resp, err := next(ctx, req)
		if err != nil {
			return nil, b.render(ctx, req.Spec().Procedure, err)
		}
		return resp, nil
	}
}

func (errorBoundaryInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (b errorBoundaryInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if err := next(ctx, conn); err != nil {
			return b.render(ctx, conn.Spec().Procedure, err)
		}
		return nil
	}
}

func (b errorBoundaryInterceptor) render(ctx context.Context, procedure string, err error) error {
	appErr, own := stderrors.AsType[*apperrors.AppError](err)
	if !own {
		// Only the returned error itself: a *connect.Error under a wrap came
		// from a call this service made and is not its answer.
		if native, ok := err.(*connect.Error); ok { //nolint:errorlint // a wrapped *connect.Error must not match
			// Connect and gRPC number their codes alike.
			answer := apperrors.New(apperrors.CodeFromGRPC(grpccodes.Code(native.Code())), "")
			logFailure(ctx, procedure, err, native.Code(), answer)
			lakta.ReportOutcome(ctx, string(answer.Code), err)

			return err
		}

		appErr = b.mappers.FromError(err)
	}

	wire := appErr.Wire()
	logFailure(ctx, procedure, err, connect.Code(wire.GRPC), wire)
	lakta.ReportOutcome(ctx, string(wire.Code), err)

	return toConnectError(wire)
}

// logFailure writes the one line a failed call gets, with the cause the
// response does not carry. answer is what the caller is told.
func logFailure(ctx context.Context, procedure string, err error, code connect.Code, answer *apperrors.AppError) {
	level := slog.LevelWarn
	if answer.HTTP >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	slox.LogAttrs(ctx, level, "connect call failed",
		slog.String("procedure", procedure),
		slog.String("code", code.String()),
		slog.String("error_code", string(answer.Code)),
		slog.Any("error", err))
}
