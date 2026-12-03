package resconnect_test

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	resconnect "github.com/Vilsol/lakta/pkg/resilience/connect"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	policyName = "api"
	unaryRPC   = "/test.Svc/Unary"
	streamRPC  = "/test.Svc/Stream"
)

// unary echoes its message; "fail" returns a Connect error of the handler's
// own and "wait" blocks until the call's context ends.
func unary(ctx context.Context, req *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	switch req.Msg.GetValue() {
	case "fail":
		return nil, connect.NewError(connect.CodeFailedPrecondition, stderrors.New("not ready yet"))
	case "wait":
		<-ctx.Done()
		return nil, ctx.Err() //nolint:wrapcheck // test double
	}
	return connect.NewResponse(wrapperspb.String(req.Msg.GetValue())), nil
}

func stream(_ context.Context, req *connect.Request[wrapperspb.StringValue], s *connect.ServerStream[wrapperspb.StringValue]) error {
	return s.Send(wrapperspb.String(req.Msg.GetValue())) //nolint:wrapcheck // test double
}

func service(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
	mux := http.NewServeMux()
	mux.Handle(unaryRPC, connect.NewUnaryHandler(unaryRPC, unary, opts...))
	mux.Handle(streamRPC, connect.NewServerStreamHandler(streamRPC, stream, opts...))
	return "/test.Svc/", mux
}

func server(limits any) *connectmod.Module {
	return connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		connectmod.WithService(service),
		connectmod.WithSlot(connectmod.SlotLimits, limits),
	)
}

// start serves the test procedures behind the named policy and returns the base URL.
func start(t *testing.T, policies ...failsafe.Policy[any]) string {
	t.Helper()

	m := server(resconnect.New(policyName))
	// The policy module is listed after the server: the slot's *policy.Registry parameter orders them.
	testkit.NewRuntimeHarness(t, m, policy.NewModule(policy.WithPolicy(policyName, policies...)))

	return "http://" + testkit.WaitForAddr(t, m).String()
}

func callUnary(t *testing.T, base, msg string) (string, error) {
	t.Helper()
	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+unaryRPC)
	resp, err := client.CallUnary(t.Context(), connect.NewRequest(wrapperspb.String(msg)))
	if err != nil {
		return "", err //nolint:wrapcheck // tests inspect the raw error
	}
	return resp.Msg.GetValue(), nil
}

func callStream(t *testing.T, base string) error {
	t.Helper()
	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+streamRPC)
	s, err := client.CallServerStream(t.Context(), connect.NewRequest(wrapperspb.String("hi")))
	testza.AssertNil(t, err)
	for s.Receive() {
		testza.AssertEqual(t, "hi", s.Msg().GetValue())
	}
	return s.Err() //nolint:wrapcheck // tests inspect the raw error
}

// errorInfoReason returns the reason of the ErrorInfo an AppError is rendered with.
func errorInfoReason(t *testing.T, err error) string {
	t.Helper()

	var cerr *connect.Error
	testza.AssertTrue(t, stderrors.As(err, &cerr))

	for _, detail := range cerr.Details() {
		value, verr := detail.Value()
		testza.AssertNoError(t, verr)
		if info, ok := value.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}

	return ""
}

func newRegistry(t *testing.T, options ...policy.Option) *policy.Registry {
	t.Helper()
	h := testkit.NewHarness(t)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), policy.NewModule(options...)))

	reg, err := lakta.Invoke[*policy.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

func TestNew_RateLimitRejectsWithResourceExhausted(t *testing.T) {
	t.Parallel()

	base := start(t, ratelimiter.NewBursty[any](1, time.Minute))

	got, err := callUnary(t, base, "hi")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "hi", got)

	// The connect module's error boundary renders the rejection like any other AppError.
	_, err = callUnary(t, base, "hi")
	var cerr *connect.Error
	testza.AssertTrue(t, stderrors.As(err, &cerr))
	testza.AssertEqual(t, connect.CodeResourceExhausted, cerr.Code())
	testza.AssertEqual(t, "rate limit exceeded", cerr.Message())
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), errorInfoReason(t, err))
}

func TestNew_OverloadRejectsUnaryAndStreamWithResourceExhausted(t *testing.T) {
	t.Parallel()

	full := bulkhead.NewBuilder[any](1).Build()
	testza.AssertNoError(t, full.AcquirePermit(t.Context()))
	base := start(t, full)

	_, err := callUnary(t, base, "hi")
	testza.AssertEqual(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	testza.AssertEqual(t, connect.CodeResourceExhausted, connect.CodeOf(callStream(t, base)))

	full.ReleasePermit()
	testza.AssertNil(t, callStream(t, base))
}

func TestNew_OpenBreakerRejectsWithUnavailable(t *testing.T) {
	t.Parallel()

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()
	base := start(t, breaker)

	_, err := callUnary(t, base, "hi")
	testza.AssertEqual(t, connect.CodeUnavailable, connect.CodeOf(err))
	testza.AssertEqual(t, string(apperrors.CodeUnavailable), errorInfoReason(t, err))
	testza.AssertEqual(t, connect.CodeUnavailable, connect.CodeOf(callStream(t, base)))
}

func TestNew_TimeoutCancelsTheHandlerWithDeadlineExceeded(t *testing.T) {
	t.Parallel()

	base := start(t, timeout.New[any](50*time.Millisecond))

	_, err := callUnary(t, base, "wait")
	testza.AssertEqual(t, connect.CodeDeadlineExceeded, connect.CodeOf(err))
	testza.AssertEqual(t, string(apperrors.CodeDeadlineExceeded), errorInfoReason(t, err))
}

func TestNew_HandlerErrorPassesThrough(t *testing.T) {
	t.Parallel()

	base := start(t, ratelimiter.NewBursty[any](10, time.Minute))

	_, err := callUnary(t, base, "fail")
	testza.AssertEqual(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}

func TestNew_MissingRegistryFailsValidate(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(server(resconnect.New(policyName))).Validate()
	testza.AssertTrue(t, stderrors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "policy.Registry")
}

func TestNew_WithRegistryNeedsNoPolicyModule(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, policy.WithPolicy(policyName, ratelimiter.NewBursty[any](1, time.Minute)))
	m := server(resconnect.New(policyName, resconnect.WithRegistry(reg)))
	testza.AssertNil(t, lakta.NewRuntime(m).Validate())

	testkit.NewRuntimeHarness(t, m)
	base := "http://" + testkit.WaitForAddr(t, m).String()

	_, err := callUnary(t, base, "hi")
	testza.AssertNil(t, err)
	_, err = callUnary(t, base, "hi")
	testza.AssertEqual(t, connect.CodeResourceExhausted, connect.CodeOf(err))
}

func TestNew_UnknownPolicyFailsInit(t *testing.T) {
	t.Parallel()

	m := server(resconnect.New("missing", resconnect.WithRegistry(newRegistry(t))))
	err := lakta.InitModule(lakta.NewContext(t.Context()), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "unknown resilience policy")
}

// A handler mounted by hand, outside any lakta module: the plain interceptor,
// and the module's error boundary rendering what it returns.
func TestInterceptor_OnAPlainHandler(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, policy.WithPolicy(policyName, ratelimiter.NewBursty[any](1, time.Minute)))
	limits, err := resconnect.Interceptor(reg, policyName)
	testza.AssertNoError(t, err)

	mux := http.NewServeMux()
	mux.Handle(unaryRPC, connect.NewUnaryHandler(unaryRPC, unary, connect.WithInterceptors(connectmod.NewErrorBoundary(nil), limits)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, err = callUnary(t, srv.URL, "hi")
	testza.AssertNil(t, err)

	_, err = callUnary(t, srv.URL, "hi")
	testza.AssertEqual(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), errorInfoReason(t, err))
}

func TestInterceptor_UnknownPolicyErrors(t *testing.T) {
	t.Parallel()

	_, err := resconnect.Interceptor(newRegistry(t), "missing")
	testza.AssertNotNil(t, err)
}
