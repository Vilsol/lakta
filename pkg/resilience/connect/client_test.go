package resconnect_test

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	resconnect "github.com/Vilsol/lakta/pkg/resilience/connect"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const policyUpstream = "upstream"

// upstream serves the test procedures; its first failures unary calls answer UNAVAILABLE.
type upstream struct {
	failures int32
	calls    atomic.Int32
}

func (u *upstream) start(t *testing.T) string {
	t.Helper()

	mux := http.NewServeMux()
	mux.Handle(unaryRPC, connect.NewUnaryHandler(unaryRPC,
		func(ctx context.Context, req *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
			if u.calls.Add(1) <= u.failures {
				return nil, connect.NewError(connect.CodeUnavailable, stderrors.New("try again"))
			}
			return unary(ctx, req)
		},
	))
	mux.Handle(streamRPC, connect.NewServerStreamHandler(streamRPC, stream))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv.URL
}

// clientOption builds what NewClient returned the way connectclient.WithSlot does.
func clientOption(t *testing.T, constructor any) connect.ClientOption { //nolint:ireturn // what connect.NewClient takes
	t.Helper()

	values, err := lakta.ConstructorFor[connect.Interceptor]("connectclient.WithSlot", constructor).Call(t.Context())
	testza.AssertNoError(t, err)

	interceptor, ok := lakta.As[connect.Interceptor](values[0])
	testza.AssertTrue(t, ok)

	return connect.WithInterceptors(interceptor)
}

func policyClient(t *testing.T, policies ...failsafe.Policy[any]) connect.ClientOption { //nolint:ireturn // as above
	t.Helper()

	reg := newRegistry(t, policy.WithPolicy(policyUpstream, policies...))

	return clientOption(t, resconnect.NewClient(policyUpstream, resconnect.WithRegistry(reg)))
}

func TestNewClient_RetriesFailedUnaryCalls(t *testing.T) {
	t.Parallel()

	up := &upstream{failures: 1}
	base := up.start(t)
	opt := policyClient(t, retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build())

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+unaryRPC, opt)
	resp, err := client.CallUnary(t.Context(), connect.NewRequest(wrapperspb.String("hi")))

	testza.AssertNil(t, err)
	testza.AssertEqual(t, "hi", resp.Msg.GetValue())
	testza.AssertEqual(t, int32(2), up.calls.Load())
}

func TestNewClient_ExhaustedRetriesKeepTheDownstreamError(t *testing.T) {
	t.Parallel()

	up := &upstream{failures: 5}
	base := up.start(t)
	opt := policyClient(t, retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build())

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+unaryRPC, opt)
	_, err := client.CallUnary(t.Context(), connect.NewRequest(wrapperspb.String("hi")))

	// What the client's error mapping classifies the failure by: the call's
	// own failure is not a rejection by the policy.
	testza.AssertEqual(t, connect.CodeUnavailable, connect.CodeOf(err))
	testza.AssertEqual(t, int32(2), up.calls.Load())

	var appErr *apperrors.AppError
	testza.AssertFalse(t, stderrors.As(err, &appErr))
}

func TestNewClient_PolicyRejectionIsAnAppError(t *testing.T) {
	t.Parallel()

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()

	spent := ratelimiter.NewBursty[any](1, time.Minute)
	testza.AssertTrue(t, spent.TryAcquirePermit())

	tests := map[string]struct {
		policy   failsafe.Policy[any]
		msg      string
		sentinel error
		code     apperrors.Code
	}{
		"rate limit":   {spent, "hi", ratelimiter.ErrExceeded, apperrors.CodeResourceExhausted},
		"open breaker": {breaker, "hi", circuitbreaker.ErrOpen, apperrors.CodeUnavailable},
		"timeout":      {timeout.New[any](50 * time.Millisecond), "wait", timeout.ErrExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			up := &upstream{}
			client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, up.start(t)+unaryRPC, policyClient(t, tt.policy))
			_, err := client.CallUnary(t.Context(), connect.NewRequest(wrapperspb.String(tt.msg)))

			var appErr *apperrors.AppError
			testza.AssertTrue(t, stderrors.As(err, &appErr))
			testza.AssertEqual(t, tt.code, appErr.Code)
			testza.AssertEqual(t, tt.code, apperrors.CodeOf(err))
			testza.AssertErrorIs(t, err, tt.sentinel)
		})
	}
}

func TestNewClient_StreamsPassThrough(t *testing.T) {
	t.Parallel()

	base := (&upstream{}).start(t)
	spent := ratelimiter.NewBursty[any](1, time.Minute)
	testza.AssertTrue(t, spent.TryAcquirePermit())
	opt := policyClient(t, spent)

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+streamRPC, opt)
	s, err := client.CallServerStream(t.Context(), connect.NewRequest(wrapperspb.String("hi")))
	testza.AssertNil(t, err)
	testza.AssertTrue(t, s.Receive())
	testza.AssertEqual(t, "hi", s.Msg().GetValue())
	testza.AssertNil(t, s.Close())
}

func TestNewClient_DependsOnTheRegistryUnlessGiven(t *testing.T) {
	t.Parallel()

	fromDI := lakta.ConstructorFor[connect.Interceptor]("test", resconnect.NewClient(policyUpstream))
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*policy.Registry]()}, fromDI.Dependencies())

	given := resconnect.NewClient("missing", resconnect.WithRegistry(newRegistry(t)))
	constructor := lakta.ConstructorFor[connect.Interceptor]("test", given)
	testza.AssertLen(t, constructor.Dependencies(), 0)

	_, err := constructor.Call(t.Context())
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "unknown resilience policy")
}
