package resgrpc_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpchealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// dialWithServerInterceptor serves a grpc.Server built by hand, outside any
// lakta module: the plain interceptors, and errgrpc rendering what they return.
//
//nolint:ireturn,unparam // the generated client interface is the usable test handle; name is a helper knob though callers all pass "api"
func dialWithServerInterceptor(t *testing.T, reg *policy.Registry, name string) grpchealth.HealthClient {
	t.Helper()

	unary, err := resgrpc.UnaryServerInterceptor(reg, name)
	testza.AssertNoError(t, err)
	stream, err := resgrpc.StreamServerInterceptor(reg, name)
	testza.AssertNoError(t, err)

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(errgrpc.UnaryServerInterceptor(), unary),
		grpc.ChainStreamInterceptor(errgrpc.StreamServerInterceptor(), stream),
	)
	grpchealth.RegisterHealthServer(server, &okHealthServer{})
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	testza.AssertNoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return grpchealth.NewHealthClient(conn)
}

type okHealthServer struct {
	grpchealth.UnimplementedHealthServer
}

func (s *okHealthServer) Check(ctx context.Context, req *grpchealth.HealthCheckRequest) (*grpchealth.HealthCheckResponse, error) {
	// A call naming the "slow" service outlasts the timeout policy.
	if req.GetService() == slowService {
		<-ctx.Done()
	}
	return &grpchealth.HealthCheckResponse{Status: grpchealth.HealthCheckResponse_SERVING}, nil
}

const slowService = "slow"

// errorInfoReason returns the reason of the ErrorInfo an AppError is rendered with.
func errorInfoReason(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

func (s *okHealthServer) Watch(_ *grpchealth.HealthCheckRequest, stream grpchealth.Health_WatchServer) error {
	return stream.Send(&grpchealth.HealthCheckResponse{Status: grpchealth.HealthCheckResponse_SERVING}) //nolint:wrapcheck // test double
}

// watch opens a Watch stream and returns the status of its first receive.
func watch(t *testing.T, client grpchealth.HealthClient) codes.Code {
	t.Helper()

	stream, err := client.Watch(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertNoError(t, err)
	_, err = stream.Recv()

	return status.Code(err)
}

func TestServerInterceptor_StreamsGoThroughThePolicy(t *testing.T) {
	t.Parallel()

	rl := ratelimiter.NewBursty[any](1, time.Minute)
	reg := newRegistry(t, policy.WithPolicy(policyAPI, rl))
	client := dialWithServerInterceptor(t, reg, policyAPI)

	testza.AssertEqual(t, codes.OK, watch(t, client)) // the first stream consumes the only permit
	testza.AssertEqual(t, codes.ResourceExhausted, watch(t, client))
}

func TestServerInterceptor_StreamBulkheadOverloadToResourceExhausted(t *testing.T) {
	t.Parallel()

	bh := bulkhead.NewBuilder[any](1).Build()
	testza.AssertNoError(t, bh.AcquirePermit(context.Background())) // saturate

	reg := newRegistry(t, policy.WithPolicy(policyAPI, bh))
	testza.AssertEqual(t, codes.ResourceExhausted, watch(t, dialWithServerInterceptor(t, reg, policyAPI)))
}

func TestServerInterceptor_BulkheadOverloadToResourceExhausted(t *testing.T) {
	t.Parallel()

	bh := bulkhead.NewBuilder[any](1).Build()
	testza.AssertNoError(t, bh.AcquirePermit(context.Background())) // saturate

	reg := newRegistry(t, policy.WithPolicy(policyAPI, bh))
	client := dialWithServerInterceptor(t, reg, policyAPI)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.ResourceExhausted, status.Code(err))
	testza.AssertEqual(t, "overloaded", status.Convert(err).Message())
}

func TestServerInterceptor_OpenBreakerToUnavailable(t *testing.T) {
	t.Parallel()

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()

	reg := newRegistry(t, policy.WithPolicy(policyAPI, breaker))
	client := dialWithServerInterceptor(t, reg, policyAPI)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.Unavailable, status.Code(err))
	testza.AssertEqual(t, string(apperrors.CodeUnavailable), errorInfoReason(err))
	testza.AssertEqual(t, codes.Unavailable, watch(t, client))
}

func TestServerInterceptor_TimeoutToDeadlineExceeded(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, policy.WithPolicy(policyAPI, timeout.New[any](20*time.Millisecond)))
	client := dialWithServerInterceptor(t, reg, policyAPI)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{Service: slowService})
	testza.AssertEqual(t, codes.DeadlineExceeded, status.Code(err))
	testza.AssertEqual(t, "request timed out", status.Convert(err).Message())
	testza.AssertEqual(t, string(apperrors.CodeDeadlineExceeded), errorInfoReason(err))
}

func TestServerInterceptor_RateLimitToResourceExhausted(t *testing.T) {
	t.Parallel()

	rl := ratelimiter.NewBursty[any](1, time.Minute)
	reg := newRegistry(t, policy.WithPolicy(policyAPI, rl))
	client := dialWithServerInterceptor(t, reg, policyAPI)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertNoError(t, err) // first call consumes the only permit

	_, err = client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.ResourceExhausted, status.Code(err))
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), errorInfoReason(err))
}

func TestServerInterceptor_OrdinaryErrorUnchanged(t *testing.T) {
	t.Parallel()

	rl := ratelimiter.NewBursty[any](100, time.Minute)
	reg := newRegistry(t, policy.WithPolicy(policyAPI, rl))

	// New is the two plain interceptors as one slot entry.
	pair, err := build[resgrpc.Interceptors](t, resgrpc.New(policyAPI, resgrpc.WithRegistry(reg)))
	testza.AssertNoError(t, err)

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(grpc.UnaryInterceptor(pair.Unary))
	grpchealth.RegisterHealthServer(server, &failHealthServer{})
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	testza.AssertNoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, err = grpchealth.NewHealthClient(conn).Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.FailedPrecondition, status.Code(err))
}

type failHealthServer struct {
	grpchealth.UnimplementedHealthServer
}

func (s *failHealthServer) Check(_ context.Context, _ *grpchealth.HealthCheckRequest) (*grpchealth.HealthCheckResponse, error) {
	return nil, status.Error(codes.FailedPrecondition, "boom") //nolint:wrapcheck // raw gRPC status is the test fixture
}
