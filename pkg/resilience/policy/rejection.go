package policy

import (
	"errors"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
)

// Rejection recognises a policy turning an execution away and returns what a
// caller is told about it, with err as the cause:
//
//	rate limit exceeded                       RESOURCE_EXHAUSTED
//	bulkhead full, adaptive limiter exceeded  RESOURCE_EXHAUSTED
//	circuit breaker open                      UNAVAILABLE
//	timeout exceeded                          DEADLINE_EXCEEDED
//
// The resilience add-ons apply it to their own policy. It is an
// apperrors.Mapper, so pass it to apperrors.NewMappers to have every server
// classify a rejection that application code returns from Run or Get:
//
//	lakta.Provide(func() *apperrors.Mappers { return apperrors.NewMappers(policy.Rejection) })
func Rejection(err error) (*apperrors.AppError, bool) {
	// The add-ons ask after every execution, and nearly all of them succeed.
	if err == nil {
		return nil, false
	}

	// An AppError already in the chain is the answer, whatever it wraps.
	// AsType, not As: the target As is given is allocated on every call.
	if _, answered := errors.AsType[*apperrors.AppError](err); answered {
		return nil, false
	}

	switch {
	case errors.Is(err, ratelimiter.ErrExceeded):
		return apperrors.ResourceExhausted("rate limit exceeded").WithCause(err), true
	case errors.Is(err, bulkhead.ErrFull), errors.Is(err, adaptivelimiter.ErrExceeded):
		return apperrors.ResourceExhausted("overloaded").WithCause(err), true
	case errors.Is(err, circuitbreaker.ErrOpen):
		return apperrors.Unavailable("circuit breaker open").WithCause(err), true
	case errors.Is(err, timeout.ErrExceeded):
		return apperrors.DeadlineExceeded("request timed out").WithCause(err), true
	default:
		return nil, false
	}
}
