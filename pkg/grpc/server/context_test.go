package grpcserver_test

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
)

// seenContext is what a handler observed on its context.
type seenContext struct {
	tenant      []string
	hasDeadline bool
	hasPeer     bool
	source      *statusSource
	invokeErr   error
}

func observe(ctx context.Context) seenContext {
	var seen seenContext

	md, _ := metadata.FromIncomingContext(ctx)
	seen.tenant = md.Get("x-tenant")
	_, seen.hasDeadline = ctx.Deadline()
	_, seen.hasPeer = peer.FromContext(ctx)
	seen.source, seen.invokeErr = lakta.Invoke[*statusSource](ctx)

	return seen
}

// contextHealthServer reports the context each handler kind receives.
type contextHealthServer struct {
	healthpb.UnimplementedHealthServer

	seen chan seenContext
}

func (s *contextHealthServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	s.seen <- observe(ctx)
	return &healthpb.HealthCheckResponse{}, nil
}

func (s *contextHealthServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	s.seen <- observe(stream.Context())
	return nil
}

func assertRequestContext(t *testing.T, seen seenContext) {
	t.Helper()

	testza.AssertEqual(t, []string{"acme"}, seen.tenant)
	testza.AssertTrue(t, seen.hasDeadline, "handler must see the client's deadline")
	testza.AssertTrue(t, seen.hasPeer, "handler must see peer info")
	testza.AssertNil(t, seen.invokeErr)
	testza.AssertNotNil(t, seen.source)
}

func TestGRPCServer_HandlerKeepsRequestContext(t *testing.T) {
	t.Parallel()

	srv := &contextHealthServer{seen: make(chan seenContext, 1)}
	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, srv),
	)
	testkit.NewRuntimeHarness(t, lakta.Provide(newStatusSource), m)

	client := dialServer(t, m)

	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), "x-tenant", "acme"), time.Minute)
	defer cancel()

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	assertRequestContext(t, <-srv.seen)

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, _ = stream.Recv() // the handler returns without sending; wait for it to finish
	assertRequestContext(t, <-srv.seen)
}

// cancelHealthServer blocks until its context ends and reports why.
type cancelHealthServer struct {
	healthpb.UnimplementedHealthServer

	reached chan struct{}
	done    chan error
}

func (s *cancelHealthServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	close(s.reached)
	<-ctx.Done()
	s.done <- ctx.Err()
	return nil, ctx.Err() //nolint:wrapcheck
}

func TestGRPCServer_ClientCancelReachesHandler(t *testing.T) {
	t.Parallel()

	srv := &cancelHealthServer{reached: make(chan struct{}), done: make(chan error, 1)}
	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, srv),
	)
	testkit.NewRuntimeHarness(t, m)

	client := dialServer(t, m)

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-srv.reached
		cancel()
	}()

	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNotNil(t, err)

	select {
	case handlerErr := <-srv.done:
		testza.AssertEqual(t, context.Canceled, handlerErr)
	case <-time.After(5 * time.Second):
		t.Fatal("handler was not cancelled when the client cancelled")
	}
}
