package resgrpc_test

import (
	"context"
	"net"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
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

func TestNewUnaryClientInterceptor_RetriesFailedCalls(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t, policy.WithPolicy(policyUpstream,
		retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build(),
	))

	srv := &flakyHealthServer{}
	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	grpchealth.RegisterHealthServer(server, srv)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	interceptor, err := build[grpc.UnaryClientInterceptor](t, resgrpc.NewUnaryClientInterceptor(policyUpstream, resgrpc.WithRegistry(reg)))
	testza.AssertNoError(t, err)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(interceptor),
	)
	testza.AssertNoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	resp, err := grpchealth.NewHealthClient(conn).Check(t.Context(), &grpchealth.HealthCheckRequest{})

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, grpchealth.HealthCheckResponse_SERVING, resp.GetStatus())
	testza.AssertEqual(t, int32(2), srv.calls.Load())
}

func TestConstructors_UnknownPolicyErrors(t *testing.T) {
	t.Parallel()
	reg := resgrpc.WithRegistry(newRegistry(t))

	_, err := build[resgrpc.Interceptors](t, resgrpc.New(policyMissing, reg))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), policyMissing)

	_, err = build[grpc.UnaryClientInterceptor](t, resgrpc.NewUnaryClientInterceptor(policyMissing, reg))
	testza.AssertNotNil(t, err)

	_, err = build[tap.ServerInHandle](t, resgrpc.NewServerInHandle(policyMissing, reg))
	testza.AssertNotNil(t, err)

	_, err = build[resgrpc.Interceptors](t, resgrpc.New(policyAPI, resgrpc.WithRegistry(nil)))
	testza.AssertNotNil(t, err)
}

func TestConstructors_DependOnTheRegistryUnlessGiven(t *testing.T) {
	t.Parallel()

	registry := []reflect.Type{reflect.TypeFor[*policy.Registry]()}

	testza.AssertEqual(t, registry, lakta.ConstructorFor[resgrpc.Interceptors]("test", resgrpc.New(policyAPI)).Dependencies())
	testza.AssertEqual(t, registry,
		lakta.ConstructorFor[grpc.UnaryClientInterceptor]("test", resgrpc.NewUnaryClientInterceptor(policyAPI)).Dependencies())
	testza.AssertEqual(t, registry, lakta.ConstructorFor[tap.ServerInHandle]("test", resgrpc.NewServerInHandle(policyAPI)).Dependencies())

	given := resgrpc.New(policyAPI, resgrpc.WithRegistry(newRegistry(t)))
	testza.AssertLen(t, lakta.ConstructorFor[resgrpc.Interceptors]("test", given).Dependencies(), 0)
}
