package resgrpc_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpchealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
	"google.golang.org/grpc/test/bufconn"
)

const (
	policyAPI      = "api"
	policyUpstream = "upstream"
	policyMissing  = "missing"
)

type flakyHealthServer struct {
	grpchealth.UnimplementedHealthServer

	calls atomic.Int32
}

func (s *flakyHealthServer) Check(_ context.Context, _ *grpchealth.HealthCheckRequest) (*grpchealth.HealthCheckResponse, error) {
	if s.calls.Add(1) == 1 {
		return nil, status.Error(codes.Unavailable, "first call always fails") //nolint:wrapcheck // raw gRPC status is the test fixture
	}
	return &grpchealth.HealthCheckResponse{Status: grpchealth.HealthCheckResponse_SERVING}, nil
}

func newRegistry(t *testing.T, options ...policy.Option) *policy.Registry {
	t.Helper()
	h := testkit.NewHarness(t)
	m := policy.NewModule(options...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

	reg, err := lakta.Invoke[*policy.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

// build calls a constructor returned by this package the way a module does.
func build[T any](t *testing.T, constructor any) (T, error) { //nolint:ireturn // generic helper
	t.Helper()

	var zero T

	values, err := lakta.ConstructorFor[T]("test", constructor).Call(t.Context())
	if err != nil {
		return zero, err //nolint:wrapcheck // the test asserts on it
	}

	built, ok := lakta.As[T](values[0])
	testza.AssertTrue(t, ok)

	return built, nil
}

// dialUpstream calls srv through a client built by hand with the policy's interceptor.
//
//nolint:ireturn // the generated client interface is the usable test handle
func dialUpstream(t *testing.T, srv grpchealth.HealthServer, policies ...failsafe.Policy[any]) grpchealth.HealthClient {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	grpchealth.RegisterHealthServer(server, srv)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	reg := newRegistry(t, policy.WithPolicy(policyUpstream, policies...))
	interceptor, err := build[grpc.UnaryClientInterceptor](t, resgrpc.NewClient(policyUpstream, resgrpc.WithRegistry(reg)))
	testza.AssertNoError(t, err)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(interceptor),
	)
	testza.AssertNoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return grpchealth.NewHealthClient(conn)
}

func TestNewClient_RetriesFailedCalls(t *testing.T) {
	t.Parallel()

	srv := &flakyHealthServer{}
	client := dialUpstream(t, srv, retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build())

	resp, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, grpchealth.HealthCheckResponse_SERVING, resp.GetStatus())
	testza.AssertEqual(t, int32(2), srv.calls.Load())
}

func TestNewClient_PolicyRejectionIsAnAppError(t *testing.T) {
	t.Parallel()

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()

	limiter := ratelimiter.NewBursty[any](1, time.Minute)
	testza.AssertTrue(t, limiter.TryAcquirePermit())

	tests := map[string]struct {
		policy   failsafe.Policy[any]
		sentinel error
		code     apperrors.Code
	}{
		"open breaker": {breaker, circuitbreaker.ErrOpen, apperrors.CodeUnavailable},
		"rate limit":   {limiter, ratelimiter.ErrExceeded, apperrors.CodeResourceExhausted},
		"timeout":      {timeout.New[any](20 * time.Millisecond), timeout.ErrExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := dialUpstream(t, &okHealthServer{}, tt.policy).Check(t.Context(), &grpchealth.HealthCheckRequest{Service: slowService})

			var appErr *apperrors.AppError
			testza.AssertTrue(t, errors.As(err, &appErr))
			testza.AssertEqual(t, tt.code, appErr.Code)
			testza.AssertEqual(t, tt.code, apperrors.CodeOf(err))
			testza.AssertErrorIs(t, err, tt.sentinel)
		})
	}
}

// The call's own failure is not the policy's rejection: it comes back as it is.
func TestNewClient_DownstreamFailurePassesThrough(t *testing.T) {
	t.Parallel()

	client := dialUpstream(t, &failHealthServer{}, ratelimiter.NewBursty[any](10, time.Minute))
	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})

	var appErr *apperrors.AppError
	testza.AssertFalse(t, errors.As(err, &appErr))
	testza.AssertEqual(t, codes.FailedPrecondition, status.Code(err))
}

func TestConstructors_UnknownPolicyErrors(t *testing.T) {
	t.Parallel()
	reg := resgrpc.WithRegistry(newRegistry(t))

	_, err := build[resgrpc.Interceptors](t, resgrpc.New(policyMissing, reg))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), policyMissing)

	_, err = build[grpc.UnaryClientInterceptor](t, resgrpc.NewClient(policyMissing, reg))
	testza.AssertNotNil(t, err)

	_, err = build[tap.ServerInHandle](t, resgrpc.NewServerInHandle(policyMissing, reg))
	testza.AssertNotNil(t, err)

	_, err = build[resgrpc.Interceptors](t, resgrpc.New(policyAPI, resgrpc.WithRegistry(nil)))
	testza.AssertNotNil(t, err)

	_, err = resgrpc.UnaryServerInterceptor(newRegistry(t), policyMissing)
	testza.AssertNotNil(t, err)

	_, err = resgrpc.StreamServerInterceptor(nil, policyAPI)
	testza.AssertNotNil(t, err)
}

func TestConstructors_DependOnTheRegistryUnlessGiven(t *testing.T) {
	t.Parallel()

	registry := []reflect.Type{reflect.TypeFor[*policy.Registry]()}

	testza.AssertEqual(t, registry, lakta.ConstructorFor[resgrpc.Interceptors]("test", resgrpc.New(policyAPI)).Dependencies())
	testza.AssertEqual(t, registry,
		lakta.ConstructorFor[grpc.UnaryClientInterceptor]("test", resgrpc.NewClient(policyAPI)).Dependencies())
	testza.AssertEqual(t, registry, lakta.ConstructorFor[tap.ServerInHandle]("test", resgrpc.NewServerInHandle(policyAPI)).Dependencies())

	given := resgrpc.New(policyAPI, resgrpc.WithRegistry(newRegistry(t)))
	testza.AssertLen(t, lakta.ConstructorFor[resgrpc.Interceptors]("test", given).Dependencies(), 0)
}
