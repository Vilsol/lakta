// Package resgrpc adapts named resilience policies to gRPC. Every function
// returns a constructor that takes the *policy.Registry from DI:
//
//	grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New("api"))
//	grpcserver.WithTapHandle(resgrpc.NewServerInHandle("api"))
//	grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream"))
//
// An unknown policy name fails the module's Init.
//
// UnaryServerInterceptor and StreamServerInterceptor are the server-side check
// for a plain grpc.Server, given the registry directly.
package resgrpc

import (
	"context"

	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/failsafegrpc"
	"github.com/samber/oops"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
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

// rejected turns a rejection by the policy into its AppError, for the error
// boundary to render; nil and every other error are returned as they are.
func rejected(err error) error {
	if appErr, ok := policy.Rejection(err); ok {
		return appErr
	}

	return err
}

// New returns a constructor for grpcserver.WithSlot, meant for SlotLimits: it
// runs unary and streaming handlers through the named policy. It is
// UnaryServerInterceptor and StreamServerInterceptor as one slot entry.
func New(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (Interceptors, error) {
		unary, err := UnaryServerInterceptor(reg, policyName)
		if err != nil {
			return Interceptors{}, err
		}

		stream, err := StreamServerInterceptor(reg, policyName)
		if err != nil {
			return Interceptors{}, err
		}

		return Interceptors{Unary: unary, Stream: stream}, nil
	})
}

// UnaryServerInterceptor runs unary handlers through the named policy. A
// rejection by the policy is returned as the AppError policy.Rejection gives
// it (rate limit and overload RESOURCE_EXHAUSTED, open circuit breaker
// UNAVAILABLE, timeout DEADLINE_EXCEEDED); other errors pass through.
//
// It is the plain form of New, for a grpc.Server built by hand. The gRPC
// server module's error boundary renders the AppError; a plain server needs
// errgrpc.UnaryServerInterceptor outside this one for that.
func UnaryServerInterceptor(reg *policy.Registry, policyName string) (grpc.UnaryServerInterceptor, error) {
	ex, err := executor(reg, policyName)
	if err != nil {
		return nil, err
	}

	inner := failsafegrpc.NewUnaryServerInterceptorWithExecutor(ex)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := inner(ctx, req, info, handler)
		return resp, rejected(err)
	}, nil
}

// StreamServerInterceptor is UnaryServerInterceptor for streaming RPCs.
//
// A streaming RPC goes through the policy as a whole: it is admitted once,
// when it opens, and a bulkhead permit or a timeout spans its lifetime. A
// policy that re-runs the handler (retry, hedge) would do so on a stream that
// may already have sent messages, so keep those on the client.
func StreamServerInterceptor(reg *policy.Registry, policyName string) (grpc.StreamServerInterceptor, error) {
	ex, err := executor(reg, policyName)
	if err != nil {
		return nil, err
	}

	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		return rejected(ex.WithContext(ss.Context()).RunWithExecution(func(exec failsafe.Execution[any]) error {
			return handler(srv, &policyStream{ServerStream: ss, ctx: exec.Context()})
		}))
	}, nil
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
// exceeded rate limit or timeout) reaches the caller as the AppError
// policy.Rejection gives it; the call's own failure is returned as it is.
func NewClient(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (grpc.UnaryClientInterceptor, error) {
		ex, err := executor(reg, policyName)
		if err != nil {
			return nil, err
		}

		inner := failsafegrpc.NewUnaryClientInterceptorWithExecutor(ex)

		return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return rejected(inner(ctx, method, req, reply, cc, invoker, opts...))
		}, nil
	})
}

// NewServerInHandle returns a constructor for grpcserver.WithTapHandle that
// checks incoming requests against the named policy before their message is
// read; prefer it over New for pure load limiting. A tap handle must not block,
// so use policies without a wait time.
//
// A tap handle runs before the slot pipeline, where no error boundary renders
// an AppError, so a rejection is answered here as the gRPC status of the
// AppError policy.Rejection gives it, with its ErrorInfo.
func NewServerInHandle(policyName string, opts ...Option) any {
	return constructor(opts, func(reg *policy.Registry) (tap.ServerInHandle, error) {
		ex, err := executor(reg, policyName)
		if err != nil {
			return nil, err
		}

		inner := failsafegrpc.NewServerInHandleWithExecutor(ex)

		return func(ctx context.Context, info *tap.Info) (context.Context, error) {
			newCtx, err := inner(ctx, info)
			return newCtx, rejectedStatus(err)
		}, nil
	})
}

func rejectedStatus(err error) error {
	appErr, ok := policy.Rejection(err)
	if !ok {
		return err
	}

	st := status.New(appErr.GRPC, appErr.Message)
	if detailed, derr := st.WithDetails(&errdetails.ErrorInfo{Reason: appErr.ReasonOrCode()}); derr == nil {
		st = detailed
	}

	return st.Err() //nolint:wrapcheck // the status is the answer
}
