package connect

import (
	"context"
	stderrors "errors"
	"log/slog"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"
)

// handlerInterceptor adapts a pair of server-side wrappers to connect.Interceptor;
// client streams pass through untouched (server chain only).
type handlerInterceptor struct {
	unary  func(connect.UnaryFunc) connect.UnaryFunc
	stream func(connect.StreamingHandlerFunc) connect.StreamingHandlerFunc
}

func (h handlerInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc { return h.unary(next) }

func (h handlerInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (h handlerInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return h.stream(next)
}

// accessLogInterceptor logs each finished call with its procedure, code and
// duration. It sits outside the error boundary, so it sees rendered codes.
type accessLogInterceptor struct{}

func (accessLogInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		start := time.Now()
		resp, err := next(ctx, req)
		logFinished(ctx, req.Spec().Procedure, start, err)
		return resp, err
	}
}

func (accessLogInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (accessLogInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		start := time.Now()
		err := next(ctx, conn)
		logFinished(ctx, conn.Spec().Procedure, start, err)
		return err
	}
}

func logFinished(ctx context.Context, procedure string, start time.Time, err error) {
	code := "ok"
	if err != nil {
		code = connect.CodeOf(err).String()
	}
	// InfoAttrs, not Info: attributes passed as ...any are each boxed, whether
	// or not the level is on.
	slox.InfoAttrs(ctx, "finished connect call",
		slog.String("procedure", procedure),
		slog.String("code", code),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()))
}

// recoveryInterceptor turns a handler panic into an oops error carrying the
// panic value and stack. The error boundary (outer) renders it as an opaque
// INTERNAL and logs the details; nothing of the panic reaches the wire.
type recoveryInterceptor struct{}

func (recoveryInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		var resp connect.AnyResponse

		err := recovered(func() error {
			var err error
			resp, err = next(ctx, req)

			return err
		})
		if err != nil {
			return nil, err
		}

		return resp, nil
	}
}

func (recoveryInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (recoveryInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return recovered(func() error { return next(ctx, conn) })
	}
}

// recovered runs call and returns a panic in it as an error. The panic value
// is formatted, not wrapped: a panic with an AppError is still a crash, and
// must not be answered as that AppError.
func recovered(call func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = oops.Errorf("panic in connect handler: %v", p)
		}
	}()

	return call()
}

// NewValidation is the built-in of SlotValidate with the validator of your
// choice: it runs validator over every request message, unary and streamed,
// mirroring pkg/validation/grpc. A violation becomes an AppError{VALIDATION}
// with one FieldViolation per violation, which the error boundary renders to
// CodeInvalidArgument + errdetails.BadRequest.
//
//	connect.ReplaceSlot(connect.SlotValidate, connect.NewValidation(validator))
func NewValidation(validator protovalidate.Validator) connect.Interceptor { //nolint:ireturn // connect.Interceptor is the library's composition unit
	return handlerInterceptor{
		unary: func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
				if err := validateMessage(validator, req.Any()); err != nil {
					return nil, err
				}
				return next(ctx, req)
			}
		},
		stream: func(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
			return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
				return next(ctx, &validatingConn{StreamingHandlerConn: conn, validator: validator})
			}
		},
	}
}

// validatingConn validates each received message of a streaming call.
type validatingConn struct {
	connect.StreamingHandlerConn

	validator protovalidate.Validator
}

func (c *validatingConn) Receive(msg any) error {
	if err := c.StreamingHandlerConn.Receive(msg); err != nil {
		return err //nolint:wrapcheck // io.EOF must reach the handler unwrapped
	}
	return validateMessage(c.validator, msg)
}

// validateMessage runs protovalidate over a request message. A non-proto request
// is skipped; a *protovalidate.ValidationError becomes an AppError{VALIDATION};
// any other error (a rule that fails at runtime) becomes errors.Internal.
func validateMessage(v protovalidate.Validator, msg any) error {
	pm, ok := msg.(proto.Message)
	if !ok {
		return nil
	}

	verr := v.Validate(pm)
	if verr == nil {
		return nil
	}

	var ve *protovalidate.ValidationError
	if stderrors.As(verr, &ve) {
		return toValidationAppError(ve)
	}
	return apperrors.Internal("validation error").WithCause(verr)
}

// toValidationAppError converts a *protovalidate.ValidationError into
// errors.Validation with one WithField per CEL violation (mirrors valgrpc).
func toValidationAppError(ve *protovalidate.ValidationError) *apperrors.AppError {
	appErr := apperrors.Validation("validation failed")
	for _, viol := range ve.Violations {
		appErr = appErr.WithField(protovalidate.FieldPathString(viol.Proto.GetField()), reason(viol))
	}
	return appErr
}

// reason normalizes a violation's rule id to match validator/v10's tag vocabulary
// so both transports emit byte-identical reasons: the final dotted segment of the
// rule id ("string.email" -> "email"); the message is the fallback when absent.
func reason(v *protovalidate.Violation) string {
	if id := v.Proto.GetRuleId(); id != "" {
		if i := strings.LastIndexByte(id, '.'); i >= 0 {
			return id[i+1:]
		}
		return id
	}
	return v.Proto.GetMessage()
}

// toConnectError renders what AppError.Wire returned as a connect.Error:
// connect.Code cast from AppError.GRPC (shared canonical numbering),
// errdetails.ErrorInfo{Reason, Domain, Metadata} always, and
// errdetails.BadRequest when Fields is non-empty.
func toConnectError(e *apperrors.AppError) *connect.Error {
	cerr := connect.NewError(connect.Code(e.GRPC), stderrors.New(e.Message))

	if info, err := connect.NewErrorDetail(&errdetails.ErrorInfo{Reason: e.ReasonOrCode(), Domain: e.Domain, Metadata: e.Meta}); err == nil {
		cerr.AddDetail(info)
	}

	if len(e.Fields) > 0 {
		violations := make([]*errdetails.BadRequest_FieldViolation, 0, len(e.Fields))
		for _, f := range e.Fields {
			violations = append(violations, &errdetails.BadRequest_FieldViolation{
				Field:       f.Field,
				Description: f.Description,
			})
		}
		if br, err := connect.NewErrorDetail(&errdetails.BadRequest{FieldViolations: violations}); err == nil {
			cerr.AddDetail(br)
		}
	}

	return cerr
}
