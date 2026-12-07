package grpcserver_test

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/health"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const (
	// Long enough for the few calls the tests make while the service drains.
	drainDelay  = 500 * time.Millisecond
	drainBounds = 5 * time.Second
	slowService = "slow"
)

// slowHealthServer answers at once, except for the service named "slow": that
// call stays in flight until it is released or its context ends.
type slowHealthServer struct {
	healthpb.UnimplementedHealthServer

	reached chan struct{}
	release chan struct{}
}

func (s *slowHealthServer) Check(ctx context.Context, req *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if req.GetService() == slowService {
		s.reached <- struct{}{}

		select {
		case <-ctx.Done():
			return nil, ctx.Err() //nolint:wrapcheck // the failure this test is about
		case <-s.release:
		}
	}

	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

// lifecycleProbe hands a test the runtime's lifecycle.
func lifecycleProbe(into **lakta.Lifecycle) lakta.Module { //nolint:ireturn // what NewRuntime takes
	return lakta.Provide(func(l *lakta.Lifecycle) *struct{} {
		*into = l
		return &struct{}{}
	})
}

// A call in flight when the shutdown signal arrives must finish: neither the
// signal nor the listener closing may cancel its context. Meanwhile the server
// keeps serving for the drain delay.
func TestGRPCServer_DrainFinishesInFlightCalls(t *testing.T) {
	t.Parallel()

	srv := &slowHealthServer{reached: make(chan struct{}, 1), release: make(chan struct{})}
	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, srv),
	)

	var lifecycle *lakta.Lifecycle

	h := testkit.NewRuntimeHarness(t, testkit.WithDrainDelay(drainDelay), lifecycleProbe(&lifecycle), m)
	client := dialServer(t, m)

	type answer struct {
		resp *healthpb.HealthCheckResponse
		err  error
	}

	inflight := make(chan answer, 1)
	go func() {
		resp, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{Service: slowService})
		inflight <- answer{resp: resp, err: err}
	}()

	select {
	case <-srv.reached:
	case <-time.After(drainBounds):
		t.Fatal("call did not reach handler")
	}

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- h.Shutdown() }()

	select {
	case <-lifecycle.DrainStarted():
	case <-time.After(drainBounds):
		t.Fatal("the service never started draining")
	}

	// Draining, but still serving: a load balancer needs time to notice.
	_, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	testkit.WaitForClosed(t, testkit.WaitForAddr(t, m))

	close(srv.release)

	got := <-inflight
	testza.AssertNil(t, got.err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVING, got.resp.GetStatus())

	select {
	case err := <-shutdownDone:
		testza.AssertNil(t, err)
	case <-time.After(drainBounds):
		t.Fatal("shutdown did not complete")
	}
}

func TestGRPCServer_HealthServiceReportsNotServingWhileDraining(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(func(c *grpcserver.Config) {
		c.Host = loopbackHost
		c.Port = 0
		c.HealthCheck = true
	})

	h := testkit.NewRuntimeHarness(t, testkit.WithDrainDelay(drainDelay), health.NewModule(), m)
	client := dialServer(t, m)

	resp, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- h.Shutdown() }()

	for deadline := time.Now().Add(drainBounds); resp.GetStatus() != healthpb.HealthCheckResponse_NOT_SERVING; {
		if time.Now().After(deadline) {
			t.Fatal("the health service never reported NOT_SERVING")
		}

		resp, err = client.Check(context.Background(), &healthpb.HealthCheckRequest{})
		testza.AssertNil(t, err, "the health service must keep answering while the service drains")
	}

	testza.AssertNil(t, <-shutdownDone)
}
