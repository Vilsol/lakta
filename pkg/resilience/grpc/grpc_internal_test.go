package resgrpc

import (
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tap handle answers outside the error boundary, so it renders the
// rejection's status itself.
func TestRejectedStatus(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in     error
		want   codes.Code
		reason apperrors.Code
	}{
		"bulkhead full":    {bulkhead.ErrFull, codes.ResourceExhausted, apperrors.CodeResourceExhausted},
		"adaptive limiter": {adaptivelimiter.ErrExceeded, codes.ResourceExhausted, apperrors.CodeResourceExhausted},
		"rate limit":       {ratelimiter.ErrExceeded, codes.ResourceExhausted, apperrors.CodeResourceExhausted},
		"circuit breaker":  {circuitbreaker.ErrOpen, codes.Unavailable, apperrors.CodeUnavailable},
		"timeout":          {timeout.ErrExceeded, codes.DeadlineExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			st, ok := status.FromError(rejectedStatus(tt.in))
			testza.AssertTrue(t, ok)
			testza.AssertEqual(t, tt.want, st.Code())
			testza.AssertLen(t, st.Details(), 1)

			info, ok := st.Details()[0].(*errdetails.ErrorInfo)
			testza.AssertTrue(t, ok)
			testza.AssertEqual(t, string(tt.reason), info.GetReason())
		})
	}

	testza.AssertNil(t, rejectedStatus(nil))

	ordinary := errors.New("boom")
	_, isStatus := status.FromError(rejectedStatus(ordinary))
	testza.AssertFalse(t, isStatus)
	testza.AssertErrorIs(t, rejectedStatus(ordinary), ordinary)
}
