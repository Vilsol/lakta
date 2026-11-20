package resconnect

import (
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
)

func TestTranslate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   error
		want connect.Code
	}{
		{name: "rate limit to resource exhausted", in: ratelimiter.ErrExceeded, want: connect.CodeResourceExhausted},
		{name: "bulkhead full to unavailable", in: bulkhead.ErrFull, want: connect.CodeUnavailable},
		{name: "adaptive limiter to unavailable", in: adaptivelimiter.ErrExceeded, want: connect.CodeUnavailable},
		{name: "open circuit breaker to unavailable", in: circuitbreaker.ErrOpen, want: connect.CodeUnavailable},
		{name: "timeout to deadline exceeded", in: timeout.ErrExceeded, want: connect.CodeDeadlineExceeded},
		{name: "wrapped sentinel", in: fmt.Errorf("policy: %w", ratelimiter.ErrExceeded), want: connect.CodeResourceExhausted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var cerr *connect.Error
			testza.AssertTrue(t, errors.As(translate(tt.in), &cerr))
			testza.AssertEqual(t, tt.want, cerr.Code())
		})
	}

	testza.AssertNil(t, translate(nil))

	// Ordinary errors pass through as the identical error value.
	ordinary := errors.New("boom")
	testza.AssertErrorIs(t, translate(ordinary), ordinary)
}
