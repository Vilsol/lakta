package errors

import (
	stderrors "errors"
	"log/slog"
	"maps"
	"slices"
)

// DownstreamError is the failure of a call this service made to another one.
// The client modules return it, carrying what the callee answered as data.
//
// It is deliberately not an answer of this service: returned from a handler
// unchanged it is rendered as UNAVAILABLE when the callee's failure was
// transient and INTERNAL otherwise, so a dependency's messages and codes do
// not leak to this service's own callers by accident. Branch on it with
// DownstreamCode and answer in this service's own words, or pass it on
// deliberately with Forward.
type DownstreamError struct {
	Code    Code              // the callee's answer as a canonical code
	Reason  string            // the callee's machine code, when it sent one
	Domain  string            // the callee's error domain, when it sent one
	Message string            // the callee's message
	Meta    map[string]string // the callee's error metadata
	Fields  []FieldViolation  // the callee's field violations
	cause   error             // the client library's error
}

// Downstream builds a DownstreamError for a callee that answered code; cause is
// the client library's own error, kept for errors.Is/As and the log.
func Downstream(code Code, cause error) *DownstreamError {
	return &DownstreamError{Code: code, cause: cause}
}

func (e *DownstreamError) Error() string {
	if e.cause == nil {
		return "downstream call failed: " + string(e.Code)
	}
	return "downstream call failed: " + e.cause.Error()
}

// Unwrap exposes the client library's error.
func (e *DownstreamError) Unwrap() error {
	return e.cause
}

// LogValue is how the failure appears in a log line.
func (e *DownstreamError) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("message", e.Error()), slog.String("downstream_code", string(e.Code))}
	if e.Reason != "" {
		attrs = append(attrs, slog.String("downstream_reason", e.Reason))
	}
	if e.Domain != "" {
		attrs = append(attrs, slog.String("downstream_domain", e.Domain))
	}

	return slog.GroupValue(attrs...)
}

func (e *DownstreamError) answer(cause error) *AppError {
	if e.Code.transient() {
		return caused(Unavailable("service unavailable"), cause)
	}
	return caused(Internal(genericMessage(CodeInternal)), cause)
}

// DownstreamCode returns the code the callee answered when err is the failure
// of a downstream call, and "" otherwise.
func DownstreamCode(err error) Code {
	if down, ok := stderrors.AsType[*DownstreamError](err); ok {
		return down.Code
	}
	return ""
}

// Forward makes a downstream failure this service's own answer: the callee's
// code, message, reason, domain, metadata and field violations are sent on to
// this service's caller. It is for a gateway or a thin facade; any other err,
// nil included, is returned unchanged.
func Forward(err error) error {
	down, ok := stderrors.AsType[*DownstreamError](err)
	if !ok {
		return err
	}

	forwarded := New(down.Code, down.Message)
	if forwarded.Message == "" {
		forwarded.Message = genericMessage(down.Code)
	}
	forwarded.Reason = down.Reason
	forwarded.Domain = down.Domain
	forwarded.Meta = maps.Clone(down.Meta)
	forwarded.Fields = slices.Clone(down.Fields)
	forwarded.cause = err

	return forwarded
}
