package errors

import "google.golang.org/grpc/codes"

// Code is the stable, transport-agnostic error classifier. It is the value
// rendered as problem+json `code`, the errdetails.ErrorInfo `Reason`, and the
// `urn:lakta:error:{code}` type URI. Treat the string values as wire contract.
type Code string

// Canonical codes. Each seeds a fixed (HTTP, codes.Code) pair via statusFor;
// constructors read that mapping so a code always renders identically.
//
//	Code                 HTTP  gRPC (codes.Code)
//	NOT_FOUND            404   NotFound
//	INVALID_ARGUMENT     400   InvalidArgument
//	VALIDATION           400   InvalidArgument
//	UNAUTHENTICATED      401   Unauthenticated
//	PERMISSION_DENIED    403   PermissionDenied
//	ALREADY_EXISTS       409   AlreadyExists
//	FAILED_PRECONDITION  400   FailedPrecondition
//	UNAVAILABLE          503   Unavailable
//	INTERNAL             500   Internal
//	DEADLINE_EXCEEDED    504   DeadlineExceeded
//	RESOURCE_EXHAUSTED   429   ResourceExhausted
//	UNIMPLEMENTED        501   Unimplemented
//	ABORTED              409   Aborted
//	CANCELED             499   Canceled
const (
	CodeNotFound           Code = "NOT_FOUND"
	CodeInvalidArgument    Code = "INVALID_ARGUMENT"
	CodeValidation         Code = "VALIDATION"
	CodeUnauthenticated    Code = "UNAUTHENTICATED"
	CodePermissionDenied   Code = "PERMISSION_DENIED"
	CodeAlreadyExists      Code = "ALREADY_EXISTS"
	CodeFailedPrecondition Code = "FAILED_PRECONDITION"
	CodeUnavailable        Code = "UNAVAILABLE"
	CodeInternal           Code = "INTERNAL"
	CodeDeadlineExceeded   Code = "DEADLINE_EXCEEDED"
	CodeResourceExhausted  Code = "RESOURCE_EXHAUSTED"
	CodeUnimplemented      Code = "UNIMPLEMENTED"
	CodeAborted            Code = "ABORTED"
	CodeCanceled           Code = "CANCELED"
)

const (
	statusBadRequest          = 400
	statusUnauthorized        = 401
	statusForbidden           = 403
	statusNotFound            = 404
	statusConflict            = 409
	statusClientClosedRequest = 499 // no standard status says the client went away; this is the one proxies log
	statusInternalServerError = 500
	statusServiceUnavailable  = 503
	statusTooManyRequests     = 429
	statusMethodNotAllowed    = 405
	statusRequestTimeout      = 408
	statusBadGateway          = 502
	statusNotImplemented      = 501
	statusGatewayTimeout      = 504
)

// lookup returns the (HTTP, codes.Code) seed for a canonical code. The bool is
// false for an unrecognized code, letting callers distinguish "unknown" from
// the INTERNAL fallback.
func lookup(code Code) (int, codes.Code, bool) {
	switch code {
	case CodeNotFound:
		return statusNotFound, codes.NotFound, true
	case CodeInvalidArgument:
		return statusBadRequest, codes.InvalidArgument, true
	case CodeValidation:
		return statusBadRequest, codes.InvalidArgument, true
	case CodeUnauthenticated:
		return statusUnauthorized, codes.Unauthenticated, true
	case CodePermissionDenied:
		return statusForbidden, codes.PermissionDenied, true
	case CodeAlreadyExists:
		return statusConflict, codes.AlreadyExists, true
	case CodeFailedPrecondition:
		return statusBadRequest, codes.FailedPrecondition, true
	case CodeUnavailable:
		return statusServiceUnavailable, codes.Unavailable, true
	case CodeInternal:
		return statusInternalServerError, codes.Internal, true
	case CodeDeadlineExceeded:
		return statusGatewayTimeout, codes.DeadlineExceeded, true
	case CodeResourceExhausted:
		return statusTooManyRequests, codes.ResourceExhausted, true
	case CodeUnimplemented:
		return statusNotImplemented, codes.Unimplemented, true
	case CodeAborted:
		return statusConflict, codes.Aborted, true
	case CodeCanceled:
		return statusClientClosedRequest, codes.Canceled, true
	default:
		return 0, codes.OK, false
	}
}

// statusFor returns the (HTTP, codes.Code) seed for code, defaulting to
// (500, codes.Internal) for an unmapped code.
func statusFor(code Code) (int, codes.Code) {
	if httpStatus, grpcCode, ok := lookup(code); ok {
		return httpStatus, grpcCode
	}
	return statusInternalServerError, codes.Internal
}

// CodeFromGRPC returns the canonical code for a gRPC status code, as a client
// classifies a callee's answer. Codes without a canonical counterpart fold
// into the nearest one, and OK is "".
func CodeFromGRPC(code codes.Code) Code {
	switch code {
	case codes.OK:
		return ""
	case codes.NotFound:
		return CodeNotFound
	case codes.InvalidArgument, codes.OutOfRange:
		return CodeInvalidArgument
	case codes.Unauthenticated:
		return CodeUnauthenticated
	case codes.PermissionDenied:
		return CodePermissionDenied
	case codes.AlreadyExists:
		return CodeAlreadyExists
	case codes.FailedPrecondition:
		return CodeFailedPrecondition
	case codes.Unavailable:
		return CodeUnavailable
	case codes.DeadlineExceeded:
		return CodeDeadlineExceeded
	case codes.ResourceExhausted:
		return CodeResourceExhausted
	case codes.Unimplemented:
		return CodeUnimplemented
	case codes.Aborted:
		return CodeAborted
	case codes.Canceled:
		return CodeCanceled
	case codes.Unknown, codes.Internal, codes.DataLoss:
		return CodeInternal
	default:
		return CodeInternal
	}
}

// CodeFromHTTP returns the canonical code for an HTTP status, as a client
// classifies a response or a server names a status it did not produce from an
// AppError. A status below 400 is ""; one without a code of its own falls
// back by class.
func CodeFromHTTP(status int) Code {
	switch status {
	case statusUnauthorized:
		return CodeUnauthenticated
	case statusForbidden:
		return CodePermissionDenied
	case statusNotFound:
		return CodeNotFound
	case statusMethodNotAllowed:
		return CodeFailedPrecondition
	case statusConflict:
		return CodeAborted
	case statusTooManyRequests:
		return CodeResourceExhausted
	case statusClientClosedRequest:
		return CodeCanceled
	case statusNotImplemented:
		return CodeUnimplemented
	case statusBadGateway, statusServiceUnavailable:
		return CodeUnavailable
	case statusRequestTimeout, statusGatewayTimeout:
		return CodeDeadlineExceeded
	}

	switch {
	case status < statusBadRequest:
		return ""
	case status < statusInternalServerError:
		return CodeInvalidArgument
	default:
		return CodeInternal
	}
}

// ServerFault reports whether the code blames the service and not its
// caller: the ones answered with an HTTP status of 500 or above. Telemetry
// marks a request failed for these and not for a caller's mistake.
func (c Code) ServerFault() bool {
	status, _ := statusFor(c)
	return c != "" && status >= statusInternalServerError
}

// CodeFromWire reads a callee's answer from its gRPC status code and the
// reason in its ErrorInfo, returning the canonical code and the reason of the
// callee's own making. A lakta callee sends its canonical code as the reason,
// which says more than the status when two codes share one (VALIDATION and
// INVALID_ARGUMENT): such a reason becomes the code and is not kept as one.
func CodeFromWire(wire codes.Code, reason string) (Code, string) {
	code := CodeFromGRPC(wire)

	switch _, grpcCode, canonical := lookup(Code(reason)); {
	case reason == "" || Code(reason) == code:
		return code, ""
	case canonical && grpcCode == wire:
		return Code(reason), ""
	default:
		return code, reason
	}
}

// transient reports whether a callee failing with this code may succeed on a
// later call, which makes the caller unavailable rather than broken.
func (c Code) transient() bool {
	switch c {
	case CodeUnavailable, CodeDeadlineExceeded, CodeResourceExhausted, CodeAborted:
		return true
	default:
		return false
	}
}
