package resconnect

import (
	"errors"
	"fmt"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
)

func TestRejected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   error
		want apperrors.Code
	}{
		{name: "rate limit to resource exhausted", in: ratelimiter.ErrExceeded, want: apperrors.CodeResourceExhausted},
		{name: "bulkhead full to resource exhausted", in: bulkhead.ErrFull, want: apperrors.CodeResourceExhausted},
		{name: "adaptive limiter to resource exhausted", in: adaptivelimiter.ErrExceeded, want: apperrors.CodeResourceExhausted},
		{name: "open circuit breaker to unavailable", in: circuitbreaker.ErrOpen, want: apperrors.CodeUnavailable},
		{name: "timeout to deadline exceeded", in: timeout.ErrExceeded, want: apperrors.CodeDeadlineExceeded},
		{name: "wrapped sentinel", in: fmt.Errorf("policy: %w", ratelimiter.ErrExceeded), want: apperrors.CodeResourceExhausted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var appErr *apperrors.AppError
			testza.AssertTrue(t, errors.As(rejected(tt.in), &appErr))
			testza.AssertEqual(t, tt.want, appErr.Code)
			testza.AssertErrorIs(t, appErr, tt.in)
		})
	}

	testza.AssertNil(t, rejected(nil))

	// Ordinary errors pass through untouched.
	ordinary := errors.New("boom")
	testza.AssertErrorIs(t, rejected(ordinary), ordinary)

	var appErr *apperrors.AppError
	testza.AssertFalse(t, errors.As(rejected(ordinary), &appErr))
}
