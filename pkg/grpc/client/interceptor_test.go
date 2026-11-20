package grpcclient_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/MarvinJWendt/testza"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// callLog records which interceptors a call passed through, in order.
type callLog struct {
	mu    sync.Mutex
	names []string
}

func (l *callLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
}

func (l *callLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	names := l.names
	l.names = nil
	return names
}

func (l *callLog) unary(name string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		l.add(name)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func (l *callLog) stream(name string) grpc.StreamClientInterceptor {
	return func(
		ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		l.add(name)
		return streamer(ctx, desc, cc, method, opts...)
	}
}

func newCallLog() *callLog { return &callLog{} }

func TestGRPCClient_InterceptorsRunInOrder(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)
	calls := newCallLog()

	consumer := make(chan healthpb.HealthClient, 1)
	m := grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = addr
			c.Insecure = true
		},
		grpcclient.WithClient(healthpb.NewHealthClient),
		grpcclient.WithUnaryInterceptor(calls.unary("value")),
		grpcclient.WithUnaryInterceptor(func(l *callLog) (grpc.UnaryClientInterceptor, error) { return l.unary("constructed"), nil }),
		grpcclient.WithUnaryInterceptor(func() grpc.UnaryClientInterceptor { return nil }),
		grpcclient.WithStreamInterceptor(calls.stream("stream value")),
		grpcclient.WithStreamInterceptor(func(l *callLog) grpc.StreamClientInterceptor { return l.stream("stream constructed") }),
		grpcclient.WithDialOptions(grpc.WithChainUnaryInterceptor(calls.unary("dial option"))),
	)

	// The provider of the constructors' dependency is listed after the client.
	testkit.NewRuntimeHarness(t, m,
		lakta.Provide(func() *callLog { return calls }),
		lakta.Provide(func(c healthpb.HealthClient) *healthConsumer {
			consumer <- c
			return &healthConsumer{client: c}
		}),
	)

	client := <-consumer

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"value", "constructed", "dial option"}, calls.take())

	_, err = client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"stream value", "stream constructed"}, calls.take())
}

func TestGRPCClient_InterceptorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	for _, option := range []grpcclient.Option{
		grpcclient.WithUnaryInterceptor(func(l *callLog) grpc.UnaryClientInterceptor { return l.unary("") }),
		grpcclient.WithStreamInterceptor(func(l *callLog) grpc.StreamClientInterceptor { return l.stream("") }),
	} {
		err := lakta.NewRuntime(grpcclient.NewModule(option)).Validate()
		testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	}
}

func TestGRPCClient_InterceptorPanicsOnWrongShape(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { grpcclient.WithUnaryInterceptor(42) })
	testza.AssertPanics(t, func() { grpcclient.WithUnaryInterceptor(newCallLog) })
	testza.AssertPanics(t, func() { grpcclient.WithStreamInterceptor(newCallLog().unary("")) })
}
