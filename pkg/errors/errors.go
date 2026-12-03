// Package errors is the transport-agnostic error substrate. An AppError value
// carries a canonical Code plus the seeded HTTP and gRPC statuses, and renders
// to both problem+json (via pkg/errors/fiber) and status+errdetails (via
// pkg/errors/grpc). The core imports only google.golang.org/grpc/codes as a
// transport-adjacent leaf; framework-error mapping lives in the renderers.
package errors

import (
	"context"
	stderrors "errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
)

// FieldViolation names one invalid input field and why it failed. Populated
// only by validation (Phase 6); auth (Phase 11) must never set it.
type FieldViolation struct {
	Field       string // dotted/bracketed path, e.g. "user.email" or "items[0].qty"
	Description string // failing rule, e.g. "required", "email", "min"
}

// AppError is an outcome the caller should see: it is the one way application
// code says "this failed, and here is what to tell whoever asked". One value
// renders to problem+json (fiber) and status+errdetails (gRPC, Connect). Any
// other error a handler returns is an internal failure: the caller is told
// INTERNAL and the error goes to the log.
//
// Construct one with the code constructors and enrich it with the With*
// builders, which return a copy, so a package-level AppError is safe to share.
// The zero value is not valid.
type AppError struct {
	Code    Code              // canonical classifier
	Reason  string            // machine code on the wire (ErrorInfo.Reason); empty means string(Code)
	Domain  string            // error domain on the wire (ErrorInfo.Domain); may be empty
	Message string            // human-safe, client-visible message
	HTTP    int               // seeded from Code; the fiber renderer's status
	GRPC    codes.Code        // seeded from Code; the gRPC renderer's status code
	Meta    map[string]string // rendered as errdetails.ErrorInfo.Metadata
	Fields  []FieldViolation  // rendered as invalid_params / errdetails.BadRequest
	cause   error             // wrapped origin; never serialized to the wire
}

// Error returns Message only (never the cause / never Meta) so an accidental
// %v never leaks internals into a log line that reaches a client.
func (e *AppError) Error() string {
	return e.Message
}

// Unwrap exposes the wrapped cause for errors.Is/As chaining.
func (e *AppError) Unwrap() error {
	return e.cause
}

// Is makes errors.Is match on what the error says rather than on identity:
// the same code and reason. The builders return copies, so a package-level
// AppError enriched with a cause is still that error to errors.Is.
func (e *AppError) Is(target error) bool {
	t, ok := target.(*AppError)
	return ok && t.Code == e.Code && t.ReasonOrCode() == e.ReasonOrCode()
}

// LogValue is how the error appears in a log line: everything Error leaves
// out, including the cause, which carries its own stack when it is an oops
// error.
func (e *AppError) LogValue() slog.Value {
	// Sized once: appending to a two-element slice would regrow it for a
	// reason and again for a cause.
	size := 2
	for _, set := range [...]bool{e.Reason != "", e.Domain != "", len(e.Meta) > 0, len(e.Fields) > 0, e.cause != nil} {
		if set {
			size++
		}
	}

	attrs := make([]slog.Attr, 0, size)
	attrs = append(attrs, slog.String("message", e.Message), slog.String("code", string(e.Code)))
	if e.Reason != "" {
		attrs = append(attrs, slog.String("reason", e.Reason))
	}
	if e.Domain != "" {
		attrs = append(attrs, slog.String("domain", e.Domain))
	}
	if len(e.Meta) > 0 {
		attrs = append(attrs, slog.Any("meta", e.Meta))
	}
	if len(e.Fields) > 0 {
		attrs = append(attrs, slog.Any("fields", e.Fields))
	}
	if e.cause != nil {
		attrs = append(attrs, slog.Any("cause", e.cause))
	}

	return slog.GroupValue(attrs...)
}

func (e *AppError) clone() *AppError {
	c := *e
	c.Meta = maps.Clone(e.Meta)
	c.Fields = slices.Clone(e.Fields)

	return &c
}

// WithField returns a copy with a FieldViolation appended.
func (e *AppError) WithField(field, desc string) *AppError {
	c := *e
	c.Meta = maps.Clone(e.Meta)
	// Clipped, so that append copies the violations and adds the new one in a
	// single allocation instead of cloning first and growing after.
	c.Fields = append(slices.Clip(e.Fields), FieldViolation{Field: field, Description: desc})

	return &c
}

// WithMeta returns a copy with Meta[k] set to v.
func (e *AppError) WithMeta(k, v string) *AppError {
	c := e.clone()
	if c.Meta == nil {
		c.Meta = make(map[string]string)
	}
	c.Meta[k] = v

	return c
}

// WithCause returns a copy wrapping err, which is logged and surfaced through
// Unwrap but never sent to a caller.
func (e *AppError) WithCause(err error) *AppError {
	c := e.clone()
	c.cause = err

	return c
}

// WithReason returns a copy with the machine-readable reason a caller can
// branch on, such as NOTE_NOT_FOUND; without one the reason is the code.
func (e *AppError) WithReason(reason string) *AppError {
	c := e.clone()
	c.Reason = reason

	return c
}

// WithDomain returns a copy naming the domain the reason belongs to.
func (e *AppError) WithDomain(domain string) *AppError {
	c := e.clone()
	c.Domain = domain

	return c
}

// Wire returns the error as it may be sent to a caller. An internal error is
// opaque: its message, reason, domain, metadata and fields describe this
// service's insides and stay in the log.
func (e *AppError) Wire() *AppError {
	if e.GRPC != codes.Internal {
		return e
	}

	return New(CodeInternal, genericMessage(CodeInternal))
}

// ReasonOrCode returns the machine code rendered as ErrorInfo.Reason.
func (e *AppError) ReasonOrCode() string {
	if e.Reason != "" {
		return e.Reason
	}
	return string(e.Code)
}

// New builds an AppError for code with the given message, seeding HTTP and GRPC
// from the mapping table. A code that is not one of the Code* constants is
// treated as INTERNAL; use WithReason for a domain-specific code.
func New(code Code, msg string) *AppError {
	httpStatus, grpcCode := statusFor(code)
	return &AppError{
		Code:    code,
		Message: msg,
		HTTP:    httpStatus,
		GRPC:    grpcCode,
	}
}

// NotFound builds a NOT_FOUND AppError.
func NotFound(msg string) *AppError { return New(CodeNotFound, msg) }

// InvalidArgument builds an INVALID_ARGUMENT AppError.
func InvalidArgument(msg string) *AppError { return New(CodeInvalidArgument, msg) }

// Validation builds a VALIDATION AppError, the one that enumerates fields.
func Validation(msg string) *AppError { return New(CodeValidation, msg) }

// Unauthenticated builds an UNAUTHENTICATED AppError.
func Unauthenticated(msg string) *AppError { return New(CodeUnauthenticated, msg) }

// PermissionDenied builds a PERMISSION_DENIED AppError.
func PermissionDenied(msg string) *AppError { return New(CodePermissionDenied, msg) }

// AlreadyExists builds an ALREADY_EXISTS AppError.
func AlreadyExists(msg string) *AppError { return New(CodeAlreadyExists, msg) }

// FailedPrecondition builds a FAILED_PRECONDITION AppError.
func FailedPrecondition(msg string) *AppError { return New(CodeFailedPrecondition, msg) }

// Unavailable builds an UNAVAILABLE AppError.
func Unavailable(msg string) *AppError { return New(CodeUnavailable, msg) }

// Internal builds an INTERNAL AppError. Its message is for the log: a caller
// is only ever told "internal error".
func Internal(msg string) *AppError { return New(CodeInternal, msg) }

// DeadlineExceeded builds a DEADLINE_EXCEEDED AppError.
func DeadlineExceeded(msg string) *AppError { return New(CodeDeadlineExceeded, msg) }

// ResourceExhausted builds a RESOURCE_EXHAUSTED AppError.
func ResourceExhausted(msg string) *AppError { return New(CodeResourceExhausted, msg) }

// Unimplemented builds an UNIMPLEMENTED AppError.
func Unimplemented(msg string) *AppError { return New(CodeUnimplemented, msg) }

// Aborted builds an ABORTED AppError.
func Aborted(msg string) *AppError { return New(CodeAborted, msg) }

// Canceled builds a CANCELED AppError: the caller went away.
func Canceled(msg string) *AppError { return New(CodeCanceled, msg) }

// FromError says what a caller is told about err, as a non-nil *AppError (nil
// in, nil out). The first rule that matches decides:
//
//  1. an *AppError anywhere in the chain is the answer;
//  2. a *DownstreamError (a call this service made failed) is UNAVAILABLE when
//     the callee's failure was transient and INTERNAL otherwise: a
//     dependency's answer is not this service's answer unless Forward says so;
//  3. an expired context deadline is DEADLINE_EXCEEDED and a cancelled
//     context is CANCELED;
//  4. anything else, an oops error included, is INTERNAL with err as cause.
//
// Framework errors (fiber.Error, grpc status) are not mapped here: that lives
// in the transport renderers so the core stays free of their imports.
func FromError(err error) *AppError {
	if err == nil {
		return nil
	}

	if appErr, ok := stderrors.AsType[*AppError](err); ok {
		return appErr
	}

	if down, ok := stderrors.AsType[*DownstreamError](err); ok {
		return down.answer(err)
	}

	switch {
	case stderrors.Is(err, context.DeadlineExceeded):
		return caused(DeadlineExceeded(genericMessage(CodeDeadlineExceeded)), err)
	case stderrors.Is(err, context.Canceled):
		return caused(Canceled(genericMessage(CodeCanceled)), err)
	}

	return caused(Internal(genericMessage(CodeInternal)), err)
}

// caused sets the cause of an error nothing else holds yet, which WithCause
// would copy first.
func caused(e *AppError, cause error) *AppError {
	e.cause = cause

	return e
}

// CodeOf returns the code a caller would be told for err by FromError, and ""
// for a nil error. Mappers registered with a server are not consulted.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	return FromError(err).Code
}

func genericMessage(code Code) string {
	// The codes FromError answers with on its own, spelled out so that a
	// request that timed out does not build its message from the code.
	switch code {
	case CodeInternal:
		return "internal error"
	case CodeDeadlineExceeded:
		return "deadline exceeded"
	case CodeCanceled:
		return "canceled"
	default:
		return strings.ToLower(strings.ReplaceAll(string(code), "_", " "))
	}
}
