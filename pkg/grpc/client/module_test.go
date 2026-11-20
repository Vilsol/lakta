package grpcclient_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// testHealthServer is a minimal gRPC health server for use in tests.
type testHealthServer struct {
	healthpb.UnimplementedHealthServer
}

func (s *testHealthServer) Check(_ context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

// startTestGRPCServer starts a raw gRPC server with the health service registered.
// Returns the server address; the server is stopped on test cleanup.
func startTestGRPCServer(t *testing.T) string {
	t.Helper()

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	testza.AssertNil(t, err)

	srv := grpc.NewServer()
	healthpb.RegisterHealthServer(srv, &testHealthServer{})

	go func() { _ = srv.Serve(lis) }()

	t.Cleanup(func() {
		srv.GracefulStop()
	})

	return lis.Addr().String()
}

func TestGRPCClientModule_Init(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)
	h := testkit.NewHarness(t)
	m := grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
	)

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestGRPCClientModule_WithClient_RegistersInDI(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)
	h := testkit.NewHarness(t)
	m := grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
		grpcclient.WithClient(healthpb.NewHealthClient),
	)

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	client, err := lakta.Invoke[healthpb.HealthClient](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, client)
}

func TestGRPCClientModule_MakesRPCCall(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)
	h := testkit.NewHarness(t)
	m := grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
		grpcclient.WithClient(healthpb.NewHealthClient),
	)

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	client, err := lakta.Invoke[healthpb.HealthClient](h.Ctx())
	testza.AssertNil(t, err)

	resp, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())
}

type healthConsumer struct {
	client healthpb.HealthClient
}

func TestGRPCClientModule_ProvidesClientToConstructor(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)

	built := make(chan *healthConsumer, 1)
	consumer := lakta.Provide(func(c healthpb.HealthClient) *healthConsumer {
		hc := &healthConsumer{client: c}
		built <- hc
		return hc
	})

	// The client module is listed after its consumer: Provides() orders it first.
	rh := testkit.NewRuntimeHarness(t, consumer, grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
		grpcclient.WithClient(healthpb.NewHealthClient),
	))

	var hc *healthConsumer
	select {
	case hc = <-built:
	case <-time.After(5 * time.Second):
		t.Fatalf("consumer was not constructed: %v", rh.Shutdown())
	}

	resp, err := hc.client.Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())
}

type ordersClient struct{ conn grpc.ClientConnInterface }

func newOrdersClient(conn grpc.ClientConnInterface) *ordersClient { return &ordersClient{conn: conn} }

type billingClient struct{ conn grpc.ClientConnInterface }

func newBillingClient(conn grpc.ClientConnInterface) *billingClient {
	return &billingClient{conn: conn}
}

func TestGRPCClientModule_TwoInstancesWithDifferentClientTypes(t *testing.T) {
	t.Parallel()

	newInstance := func(name string, typed grpcclient.Option) *grpcclient.Module {
		return grpcclient.NewModule(
			grpcclient.WithName(name),
			func(c *grpcclient.Config) {
				c.Target = "127.0.0.1:1" // never dialled
				c.Insecure = true
			},
			typed,
			grpcclient.WithClient(healthpb.NewHealthClient),
		)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		orders  *ordersClient
		billing *billingClient
		shared  lakta.Instances[healthpb.HealthClient]
	)

	probe := testkit.NewMockModule()
	probe.OnInit = func(ctx context.Context) error {
		var err error

		// A type only one instance registers resolves without naming it.
		orders, err = lakta.Invoke[*ordersClient](ctx)
		testza.AssertNil(t, err)
		billing, err = lakta.Invoke[*billingClient](ctx)
		testza.AssertNil(t, err)

		shared, err = lakta.Invoke[lakta.Instances[healthpb.HealthClient]](ctx)
		testza.AssertNil(t, err)

		cancel() // nothing blocks in Start, so this ends the run once every module is up
		return nil
	}

	err := lakta.NewRuntime(
		newInstance("orders", grpcclient.WithClient(newOrdersClient)),
		newInstance("billing", grpcclient.WithClient(newBillingClient)),
		probe,
	).RunContext(ctx)
	testza.AssertNil(t, err)

	testza.AssertNotNil(t, orders)
	testza.AssertNotNil(t, billing)
	testza.AssertTrue(t, orders.conn != billing.conn)
	testza.AssertEqual(t, []string{"billing", "orders"}, shared.Names())
}

func TestGRPCClientModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.grpc.client.default", grpcclient.NewModule().ConfigPath())
}

func TestGRPCClientModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", grpcclient.NewModule().Name())
	testza.AssertEqual(t, "custom", grpcclient.NewModule(grpcclient.WithName("custom")).Name())
}
