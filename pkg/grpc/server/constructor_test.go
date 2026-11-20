package grpcserver_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

type statusSource struct {
	status healthpb.HealthCheckResponse_ServingStatus
}

func newStatusSource() *statusSource {
	return &statusSource{status: healthpb.HealthCheckResponse_NOT_SERVING}
}

// injectedHealthServer answers from a dependency it received at construction.
type injectedHealthServer struct {
	healthpb.UnimplementedHealthServer

	source *statusSource
}

func newInjectedHealthServer(source *statusSource) *injectedHealthServer {
	return &injectedHealthServer{source: source}
}

func (s *injectedHealthServer) Check(context.Context, *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	return &healthpb.HealthCheckResponse{Status: s.source.status}, nil
}

func TestGRPCServer_WithService_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, newInjectedHealthServer),
	)

	// The provider is listed after its consumer: order comes from the signature.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newStatusSource))

	resp, err := dialServer(t, m).Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_NOT_SERVING, resp.GetStatus())
}

func TestGRPCServer_WithService_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(
		grpcserver.WithService(&healthpb.Health_ServiceDesc, newInjectedHealthServer),
	)

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "statusSource")
}

func TestGRPCServer_WithService_WrongTypeFailsInit(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(
		grpcserver.WithService(&healthpb.Health_ServiceDesc, newStatusSource),
	)

	err := lakta.InitModule(lakta.NewContext(t.Context()), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "does not implement")
}

func newStatusInterceptor(source *statusSource) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		source.status = healthpb.HealthCheckResponse_SERVICE_UNKNOWN
		return handler(ctx, req)
	}
}

func TestGRPCServer_WithUnaryInterceptor_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	var order []string

	plain := func(name string) grpc.UnaryServerInterceptor {
		return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			order = append(order, name)
			return handler(ctx, req)
		}
	}

	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, newInjectedHealthServer),
		grpcserver.WithUnaryInterceptor(plain("first")),
		grpcserver.WithUnaryInterceptor(func(source *statusSource) grpc.UnaryServerInterceptor {
			inner := newStatusInterceptor(source)
			return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				order = append(order, "constructed")
				return inner(ctx, req, info, handler)
			}
		}),
		grpcserver.WithUnaryInterceptor(plain("last")),
	)

	testkit.NewRuntimeHarness(t, m, lakta.Provide(newStatusSource))

	// The constructed interceptor mutates the source the service reads from.
	resp, err := dialServer(t, m).Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVICE_UNKNOWN, resp.GetStatus())
	testza.AssertEqual(t, []string{"first", "constructed", "last"}, order)
}

func TestGRPCServer_WithUnaryInterceptor_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(grpcserver.WithUnaryInterceptor(newStatusInterceptor))

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
}

func TestGRPCServer_WithUnaryInterceptor_PanicsOnWrongShape(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { grpcserver.WithUnaryInterceptor(newStatusSource) })
	testza.AssertPanics(t, func() { grpcserver.WithStreamInterceptor(42) })
}
