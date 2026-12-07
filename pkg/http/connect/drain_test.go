package connect_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	testv1 "github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1"
	"github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1/testv1connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

const (
	// Long enough for the few calls the test makes while the service drains.
	drainDelay  = 500 * time.Millisecond
	drainBounds = 5 * time.Second
	slowMessage = "slow"
)

// slowEchoServer echoes at once, except for the message "slow": that call
// stays in flight until it is released or its context ends.
type slowEchoServer struct {
	testv1connect.UnimplementedEchoServiceHandler

	reached chan struct{}
	release chan struct{}
}

func (s *slowEchoServer) Echo(ctx context.Context, req *connect.Request[testv1.EchoRequest]) (*connect.Response[testv1.EchoResponse], error) {
	if req.Msg.GetMessage() == slowMessage {
		s.reached <- struct{}{}

		select {
		case <-ctx.Done():
			return nil, ctx.Err() //nolint:wrapcheck // the failure this test is about
		case <-s.release:
		}
	}

	return connect.NewResponse(&testv1.EchoResponse{Message: req.Msg.GetMessage()}), nil
}

// A call in flight when the shutdown signal arrives must finish: neither the
// signal nor the listener closing may cancel its context. Meanwhile the server
// keeps serving for the drain delay.
func TestConnectModule_DrainFinishesInFlightCalls(t *testing.T) {
	t.Parallel()

	srv := &slowEchoServer{reached: make(chan struct{}, 1), release: make(chan struct{})}
	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithService(func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
			return testv1connect.NewEchoServiceHandler(srv, opts...)
		}),
	)

	var lifecycle *lakta.Lifecycle

	h := testkit.NewRuntimeHarness(
		t,
		testkit.WithDrainDelay(drainDelay),
		lakta.Provide(func(l *lakta.Lifecycle) *struct{} {
			lifecycle = l
			return &struct{}{}
		}),
		m,
	)

	addr := testkit.WaitForAddr(t, m)
	client := testv1connect.NewEchoServiceClient(http.DefaultClient, "http://"+addr.String())

	type answer struct {
		resp *connect.Response[testv1.EchoResponse]
		err  error
	}

	inflight := make(chan answer, 1)
	go func() {
		resp, err := client.Echo(context.Background(), connect.NewRequest(&testv1.EchoRequest{Message: slowMessage}))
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
	fast, err := client.Echo(context.Background(), connect.NewRequest(&testv1.EchoRequest{Message: "hi"}))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "hi", fast.Msg.GetMessage())

	testkit.WaitForClosed(t, addr)

	close(srv.release)

	got := <-inflight
	testza.AssertNil(t, got.err)
	testza.AssertEqual(t, slowMessage, got.resp.Msg.GetMessage())

	select {
	case err := <-shutdownDone:
		testza.AssertNil(t, err)
	case <-time.After(drainBounds):
		t.Fatal("shutdown did not complete")
	}
}
