// Package resgrpc adapts named resilience policies to gRPC. Every function
// returns a constructor that takes the *policy.Registry from DI:
//
//	grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New("api"))
//	grpcserver.WithTapHandle(resgrpc.NewServerInHandle("api"))
//	grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream"))
//
// An unknown policy name fails the module's Init.
package resgrpc

import (
	"context"
	"errors"

	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/failsafegrpc"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/samber/oops"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
)

// Interceptors is the unary and stream halves of a server-side policy. It is
// the same type as grpcserver.Interceptors, spelled out here so this package
// does not depend on the server module.
type Interceptors = struct {
	Unary  grpc.UnaryServerInterceptor
	Stream grpc.StreamServerInterceptor
}

type options struct {
	registry    *policy.Registry
	registrySet bool
}

// Option configures a constructor.
type Option func(*options)

// WithRegistry uses r instead of the *policy.Registry from DI.
func WithRegistry(r *policy.Registry) Option {
	return func(o *options) {
		o.registry = r
		o.registrySet = true
	}
}

// constructor returns build itself, so its registry parameter comes from DI,
// or binds the registry given through WithRegistry.
func constructor[T any](opts []Option, build func(reg *policy.Registry) (T, error)) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registrySet {
		return func() (T, error) { return build(o.registry) }
	}

	return build
}

func executor(reg *policy.Registry, policyName string) (failsafe.Executor[any], error) {
	if reg == nil {
		return nil, oops.Errorf("resilience: registry must not be nil")
	}

	ex, err := reg.Executor(policyName)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to resolve resilience policy")
	}

	return ex, nil
}

// translateOverload rewrites failsafe policy sentinels to gRPC status codes,
// preserving nil and passing non-sentinel errors through untouched:
//
//	bulkhead.ErrFull, adaptivelimiter.ErrExceeded -> codes.Unavailable        (transient; client retries)
//	circuitbreaker.ErrOpen                        -> codes.Unavailable        (transient; client retries)
//	ratelimiter.ErrExceeded                       -> codes.ResourceExhausted  (quota)
//	timeout.ErrExceeded                           -> codes.DeadlineExceeded
func translateOverload(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bulkhead.ErrFull), errors.Is(err, adaptivelimiter.ErrExceeded):
		return status.Error(codes.Unavailable, "overloaded") //nolint:wrapcheck // status error is the translation, not a wrapped cause
	case errors.Is(err, circuitbreaker.ErrOpen):
		return status.Error(codes.Unavailable, "circuit breaker open") //nolint:wrapcheck // status error is the translation, not a wrapped cause
	case errors.Is(err, ratelimiter.ErrExceeded):
		return status.Error(codes.ResourceExhausted, "rate limit exceeded") //nolint:wrapcheck // status error is the translation, not a wrapped cause
	case errors.Is(err, timeout.ErrExceeded):
		return status.Error(codes.DeadlineExceeded, "request timed out") //nolint:wrapcheck // status error is the translation, not a wrapped cause
	default:
		return err
	}
}

// New returns a constructor for grpcserver.WithSlot, meant for SlotLimits: it
// runs unary and streaming handlers through the named policy and translates
// overload sentinels to gRPC status codes, which the error boundary passes on
// unchanged.
//
// A streaming RPC goes through the policy as a whole: it is admitted once,
// when it opens, and a bulkhead permit or a timeout spans its lifetime. A
// policy that re-runs the handler (retry, hedge) would do so on a stream that
// may already have sent messages, so keep those on the client.
func New(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (Interceptors, error) {
		ex, err := executor(reg, policyName)
		if err != nil {
			return Interceptors{}, err
		}

		unary := failsafegrpc.NewUnaryServerInterceptorWithExecutor(ex)

		return Interceptors{
			Unary: func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				resp, err := unary(ctx, req, info, handler)
				return resp, translateOverload(err)
			},
			Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
				err := ex.WithContext(ss.Context()).RunWithExecution(func(exec failsafe.Execution[any]) error {
					return handler(srv, &policyStream{ServerStream: ss, ctx: exec.Context()})
				})
				return translateOverload(err)
			},
		}, nil
	})
}

// policyStream hands the handler the execution's context, which carries
// policy-driven cancellation such as a timeout.
type policyStream struct {
	grpc.ServerStream

	ctx context.Context //nolint:containedctx // a stream carries its context
}

func (s *policyStream) Context() context.Context { return s.ctx }

// NewClient returns a constructor for grpcclient.WithSlot, meant for
// lakta.ClientSlotResilience: it runs unary calls through the named policy,
// so a retry policy re-sends the call. That slot is outside the
// client's deadline and auth slots, which therefore apply to each attempt.
// Streaming calls are left alone: a stream that has sent messages cannot be
// replayed. A rejection by the policy itself (an open circuit breaker, an
// exceeded rate limit or timeout) reaches the caller as the policy's own
// error, not as a gRPC status.
func NewClient(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (grpc.UnaryClientInterceptor, error) {
		ex, err := executor(reg, policyName)
		if err != nil {
			return nil, err
		}

		return failsafegrpc.NewUnaryClientInterceptorWithExecutor(ex), nil
	})
}

// NewServerInHandle returns a constructor for grpcserver.WithTapHandle that
// checks incoming requests against the named policy before their message is
// read; prefer it over New for pure load limiting. It translates overload
// sentinels to gRPC status codes. A tap handle must not block, so use policies
// without a wait time.
func NewServerInHandle(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (tap.ServerInHandle, error) {
		ex, err := executor(reg, policyName)
		if err != nil {
			return nil, err
		}

		inner := failsafegrpc.NewServerInHandleWithExecutor(ex)

		return func(ctx context.Context, info *tap.Info) (context.Context, error) {
			newCtx, err := inner(ctx, info)
			return newCtx, translateOverload(err)
		}, nil
	})
}
