// Package resconnect adapts named resilience policies into Connect
// interceptors. New returns a constructor for the connect server module's
// limits slot, NewClient one for the connect client module's resilience slot:
//
//	connect.WithSlot(connect.SlotLimits, resconnect.New("api"))
//	connectclient.WithSlot(lakta.ClientSlotResilience, resconnect.NewClient("upstream"))
//
// Retry policies re-run the handler, which is rarely safe server-side; prefer
// rate_limit, bulkhead, circuit_breaker, and timeout policies in server
// interceptors and keep retries on the client.
package resconnect

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/samber/oops"
)

type options struct {
	registry *policy.Registry
}

// Option configures the interceptor.
type Option func(*options)

// WithRegistry uses reg instead of the *policy.Registry from DI.
func WithRegistry(reg *policy.Registry) Option {
	return func(o *options) { o.registry = reg }
}

// New returns a constructor for connect.WithSlot(connect.SlotLimits, ...) of
// the interceptor Interceptor builds. Its *policy.Registry parameter makes the
// connect module depend on the policy module, wherever the two are listed; with
// WithRegistry the constructor takes no parameters.
func New(policyName string, opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registry != nil {
		return func() (connect.Interceptor, error) { return Interceptor(o.registry, policyName) }
	}

	return func(reg *policy.Registry) (connect.Interceptor, error) { return Interceptor(reg, policyName) }
}

// NewClient returns a constructor for connectclient.WithSlot, meant for
// lakta.ClientSlotResilience: it runs unary calls through the named policy,
// so a retry policy re-sends the call. That slot is outside the client's
// deadline and auth slots, which therefore apply to each attempt, and inside
// its error mapping, so the policy decides on the downstream's own Connect
// error. Streaming calls are left alone: a stream that has sent messages
// cannot be replayed. A rejection by the policy itself (an open circuit
// breaker, an exceeded rate limit or timeout) is returned as the policy's own
// error, which the client's error mapping turns into UNAVAILABLE.
//
// Like New, it takes the *policy.Registry from DI unless WithRegistry is given.
func NewClient(policyName string, opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	build := func(reg *policy.Registry) (connect.Interceptor, error) {
		ex, err := reg.Executor(policyName)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to resolve resilience policy")
		}

		return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
				result, err := ex.WithContext(ctx).GetWithExecution(func(exec failsafe.Execution[any]) (any, error) {
					return next(exec.Context(), req)
				})
				if err != nil {
					return nil, err //nolint:wrapcheck // the downstream's or the policy's error, for the client's error mapping
				}

				resp, _ := result.(connect.AnyResponse)

				return resp, nil
			}
		}), nil
	}

	if o.registry != nil {
		return func() (connect.Interceptor, error) { return build(o.registry) }
	}

	return build
}

// Interceptor runs unary and streaming handlers through the named policy,
// mapping policy rejections to Connect codes: rate limit to ResourceExhausted,
// bulkhead/adaptive-limiter overload and an open circuit breaker to
// Unavailable, timeout to DeadlineExceeded. Other errors pass through
// untouched. It is the direct form for one handler's own options; use New for
// the module's limits slot.
func Interceptor(reg *policy.Registry, policyName string) (connect.Interceptor, error) { //nolint:ireturn // a slot holds the interface
	ex, err := reg.Executor(policyName)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to resolve resilience policy")
	}

	return &interceptor{executor: ex}, nil
}

type interceptor struct {
	executor failsafe.Executor[any]
}

func (i *interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		result, err := i.executor.WithContext(ctx).GetWithExecution(func(exec failsafe.Execution[any]) (any, error) {
			return next(exec.Context(), req)
		})
		if err != nil {
			return nil, translate(err)
		}

		resp, _ := result.(connect.AnyResponse)

		return resp, nil
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i *interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return translate(i.executor.WithContext(ctx).RunWithExecution(func(exec failsafe.Execution[any]) error {
			return next(exec.Context(), conn)
		}))
	}
}

// translate rewrites failsafe policy sentinels to Connect errors, which the
// connect module's error boundary passes through with their code; nil and
// every other error are returned as they are.
func translate(err error) error {
	switch {
	case errors.Is(err, ratelimiter.ErrExceeded):
		return connect.NewError(connect.CodeResourceExhausted, errors.New("rate limit exceeded"))
	case errors.Is(err, bulkhead.ErrFull), errors.Is(err, adaptivelimiter.ErrExceeded):
		return connect.NewError(connect.CodeUnavailable, errors.New("overloaded"))
	case errors.Is(err, circuitbreaker.ErrOpen):
		return connect.NewError(connect.CodeUnavailable, errors.New("circuit breaker open"))
	case errors.Is(err, timeout.ErrExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, errors.New("request timed out"))
	default:
		return err
	}
}
