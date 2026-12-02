package grpcclient_test

import (
	"context"
	"net"
	"testing"

	"github.com/MarvinJWendt/testza"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

const upstreamRequestID = "0195f2c4-7a3e-7c1b-9d2f-3b6a5e4d2c10"

// requestIDServer reports the request ID each handler was called with.
type requestIDServer struct {
	healthpb.UnimplementedHealthServer

	seen chan string
}

func (s *requestIDServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	s.seen <- lakta.RequestID(ctx)
	return &healthpb.HealthCheckResponse{}, nil
}

func (s *requestIDServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	s.seen <- lakta.RequestID(stream.Context())
	return nil
}

// metadataServer reports the metadata each call arrived with.
type metadataServer struct {
	healthpb.UnimplementedHealthServer

	seen chan metadata.MD
}

func (s *metadataServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.seen <- md
	return &healthpb.HealthCheckResponse{}, nil
}

func (s *metadataServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	md, _ := metadata.FromIncomingContext(stream.Context())
	s.seen <- md
	return nil
}

func startMetadataServer(t *testing.T) (string, *metadataServer) {
	t.Helper()

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	testza.AssertNil(t, err)

	service := &metadataServer{seen: make(chan metadata.MD, 1)}
	srv := grpc.NewServer()
	healthpb.RegisterHealthServer(srv, service)

	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.GracefulStop)

	return lis.Addr().String(), service
}

func healthClient(t *testing.T, addr string, options ...grpcclient.Option) healthpb.HealthClient { //nolint:ireturn // grpc client is inherently an interface
	t.Helper()

	return healthClientIn(t, testkit.NewHarness(t), addr, options...)
}

// healthClientIn initializes a client module against h, whose DI the slot
// constructors resolve their parameters from.
func healthClientIn(t *testing.T, h *testkit.Harness, addr string, options ...grpcclient.Option) healthpb.HealthClient { //nolint:ireturn // as above
	t.Helper()

	m := grpcclient.NewModule(append([]grpcclient.Option{
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
		grpcclient.WithClient(healthpb.NewHealthClient),
	}, options...)...)

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	client, err := lakta.Invoke[healthpb.HealthClient](h.Ctx())
	testza.AssertNil(t, err)

	return client
}

func drain(t *testing.T, stream grpc.ServerStreamingClient[healthpb.HealthCheckResponse], err error) {
	t.Helper()

	testza.AssertNil(t, err)
	_, _ = stream.Recv() // the handler returns without sending; wait for it to finish
}

func TestGRPCClient_ForwardsRequestIDToALaktaServer(t *testing.T) {
	t.Parallel()

	service := &requestIDServer{seen: make(chan string, 1)}
	server := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, service),
	)
	testkit.NewRuntimeHarness(t, server)

	client := healthClient(t, testkit.WaitForAddr(t, server).String())
	ctx := lakta.WithRequestID(t.Context(), upstreamRequestID)

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, upstreamRequestID, <-service.seen)

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	drain(t, stream, err)
	testza.AssertEqual(t, upstreamRequestID, <-service.seen)
}

func TestGRPCClient_SendsNoRequestIDOutsideARequest(t *testing.T) {
	t.Parallel()

	addr, service := startMetadataServer(t)
	client := healthClient(t, addr)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertLen(t, (<-service.seen).Get(grpcserver.RequestIDMetadataKey), 0)
}

func TestGRPCClient_RequestIDReplacesTheCallersMetadata(t *testing.T) {
	t.Parallel()

	addr, service := startMetadataServer(t)
	client := healthClient(t, addr)

	ctx := metadata.AppendToOutgoingContext(t.Context(), grpcserver.RequestIDMetadataKey, "stale", "x-tenant", "acme")
	ctx = lakta.WithRequestID(ctx, upstreamRequestID)

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	seen := <-service.seen
	testza.AssertEqual(t, []string{upstreamRequestID}, seen.Get(grpcserver.RequestIDMetadataKey))
	testza.AssertEqual(t, []string{"acme"}, seen.Get("x-tenant"))
}

func TestGRPCClient_ReplacingTheRequestIDSlotStopsForwarding(t *testing.T) {
	t.Parallel()

	addr, service := startMetadataServer(t)
	client := healthClient(t, addr, grpcclient.ReplaceSlot(lakta.ClientSlotRequestID))
	ctx := lakta.WithRequestID(t.Context(), upstreamRequestID)

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertLen(t, (<-service.seen).Get(grpcserver.RequestIDMetadataKey), 0)

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	drain(t, stream, err)
	testza.AssertLen(t, (<-service.seen).Get(grpcserver.RequestIDMetadataKey), 0)
}
