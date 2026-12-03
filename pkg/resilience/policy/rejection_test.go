package policy_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
)

func TestRejection_ClassifiesPolicySentinels(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		code apperrors.Code
	}{
		"rate limit":       {ratelimiter.ErrExceeded, apperrors.CodeResourceExhausted},
		"bulkhead":         {bulkhead.ErrFull, apperrors.CodeResourceExhausted},
		"adaptive limiter": {adaptivelimiter.ErrExceeded, apperrors.CodeResourceExhausted},
		"circuit breaker":  {circuitbreaker.ErrOpen, apperrors.CodeUnavailable},
		"timeout":          {timeout.ErrExceeded, apperrors.CodeDeadlineExceeded},
		"wrapped":          {fmt.Errorf("call billing: %w", circuitbreaker.ErrOpen), apperrors.CodeUnavailable},
		"retries run out":  {retrypolicy.ExceededError{LastError: timeout.ErrExceeded}, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rejected, ok := policy.Rejection(tt.err)
			testza.AssertTrue(t, ok)
			testza.AssertEqual(t, tt.code, rejected.Code)
			testza.AssertEqual(t, "", rejected.Reason)
			testza.AssertErrorIs(t, rejected, tt.err)
		})
	}
}

func TestRejection_LeavesOtherErrorsAlone(t *testing.T) {
	t.Parallel()

	answered := apperrors.NotFound("no such note").WithCause(circuitbreaker.ErrOpen)

	for name, err := range map[string]error{
		"nil":               nil,
		"handler error":     errFlaky,
		"retries exhausted": retrypolicy.ExceededError{LastError: errFlaky},
		"context deadline":  context.DeadlineExceeded,
		"already answered":  answered,
	} {
		rejected, ok := policy.Rejection(err)
		testza.AssertFalse(t, ok, name)
		testza.AssertNil(t, rejected, name)
	}
}

// A sentinel that application code returns from Run renders as INTERNAL on its
// own and as the rejection once the function is one of the app's mappers.
func TestRejection_AsMapper(t *testing.T) {
	t.Parallel()

	reg := setup(t, nil, policy.WithPolicy("limited", ratelimiter.NewBursty[any](1, time.Minute)))
	run := func() error {
		return reg.Run(t.Context(), "limited", func(context.Context) error { return nil })
	}
	testza.AssertNoError(t, run())

	err := fmt.Errorf("export notes: %w", run())
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.CodeOf(err))

	mappers := apperrors.NewMappers(policy.Rejection)
	mapped := mappers.FromError(err)
	testza.AssertEqual(t, apperrors.CodeResourceExhausted, mapped.Code)
	testza.AssertEqual(t, "rate limit exceeded", mapped.Message)
	testza.AssertTrue(t, errors.Is(mapped, ratelimiter.ErrExceeded))

	testza.AssertEqual(t, apperrors.CodeInternal, mappers.FromError(errFlaky).Code)
}
