package authgrpc_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

const benchRules = 50

// fiftyRules is a table the size of a real service's: own, the rules for the
// health service's procedures, and one rule per procedure of other services.
func fiftyRules(own ...string) authz.Rules {
	rules := make(authz.Rules, benchRules)
	for _, procedure := range own {
		rules[procedure] = authz.AnyScope(scopeRead)
	}
	for i := len(own); i < benchRules; i++ {
		rules[fmt.Sprintf("/bench.v1.Service%02d/Method", i)] = authz.AnyScope(scopeRead)
	}

	return rules
}

func benchPrincipal() *verifier.Principal {
	return &verifier.Principal{Subject: "bench", Scopes: []string{"profile", "email", scopeRead}}
}

// authenticated stands in for token verification: it puts a ready principal
// in the context, so the benchmarks measure authorization alone.
func authenticated() grpcserver.Interceptors {
	principal := benchPrincipal()

	return grpcserver.Interceptors{
		Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			return handler(verifier.ContextWithPrincipal(ctx, principal), req)
		},
		Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			return handler(srv, ss)
		},
	}
}

// BenchmarkAuthorize is the authorization entry called directly: one lookup
// in a table of fifty rules and the rule's check.
func BenchmarkAuthorize(b *testing.B) {
	tables := map[string]authz.Rules{
		"exact_rule":    fiftyRules(procCheck, procList, procWatch),
		"wildcard_rule": fiftyRules("/grpc.health.v1.Health/*"),
	}

	for name, rules := range tables {
		b.Run(name, func(b *testing.B) {
			call := authorizeCall(rules)

			b.ReportAllocs()
			for b.Loop() {
				if err := call(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func authorizeCall(rules authz.Rules) func() error {
	interceptor := authgrpc.AuthzUnaryServerInterceptor(rules)

	ctx := verifier.ContextWithPrincipal(context.Background(), benchPrincipal())
	req := &healthpb.HealthCheckRequest{}
	resp := &healthpb.HealthCheckResponse{}
	info := &grpc.UnaryServerInfo{FullMethod: procCheck}
	handler := grpc.UnaryHandler(func(context.Context, any) (any, error) { return resp, nil })

	return func() error {
		_, err := interceptor(ctx, req, info, handler)
		return err
	}
}

// runServer runs server in a runtime that logs to nowhere and returns a
// client for it. It listens on loopback: the module cannot be served on an
// in-memory connection from outside its package.
func runServer(b *testing.B, server *grpcserver.Module) healthpb.HealthClient { //nolint:ireturn // the generated client interface
	b.Helper()

	ctx, cancel := context.WithCancel(lakta.NewContext(context.Background()))
	//nolint:sloglint // slog.DiscardHandler would skip the formatting a served call pays for
	lakta.ProvideValue(ctx, slog.New(slog.NewJSONHandler(io.Discard, nil)))

	runtime := lakta.NewRuntime(server)
	stopped := make(chan struct{})
	var runErr error
	go func() {
		defer close(stopped)
		runErr = runtime.RunContext(ctx)
	}()
	b.Cleanup(func() {
		cancel()
		<-stopped
	})

	// Ready closes before the server listens; Addr is nil until it does.
	for server.Addr() == nil {
		select {
		case <-stopped:
			b.Fatalf("the runtime stopped before serving: %v", runErr)
		default:
			time.Sleep(time.Millisecond)
		}
	}

	conn, err := grpc.NewClient(server.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(b, err)
	b.Cleanup(func() { _ = conn.Close() })

	return healthpb.NewHealthClient(conn)
}

// BenchmarkServerWithAuthorizer is one unary call to a default server over
// loopback, with and without WithAuthorizer. The network dominates the time;
// the allocation columns are the comparison.
func BenchmarkServerWithAuthorizer(b *testing.B) {
	servers := map[string][]grpcserver.Option{
		"defaults": nil,
		"defaults_with_authorizer": {
			authgrpc.WithAuthorizer(fiftyRules(procCheck, procList, procWatch)),
			grpcserver.ReplaceSlot(grpcserver.SlotAuth, authenticated()),
		},
	}

	for name, options := range servers {
		b.Run(name, func(b *testing.B) {
			server, _ := healthServer(options...)
			client := runServer(b, server)
			req := &healthpb.HealthCheckRequest{}

			b.ReportAllocs()
			b.ResetTimer()

			for b.Loop() {
				if _, err := client.Check(context.Background(), req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// An exact rule is one map lookup and a scan of the caller's scopes. The two
// allocations are in authz.Rules: the method value its scope check passes to
// slices.ContainsFunc, and the target of an errors.As it does not reach. A
// wildcard rule is found by scanning the table and is not budgeted.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_AuthorizeExactRule(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const (
		runs   = 200
		budget = 2
	)

	call := authorizeCall(fiftyRules(procCheck))
	allocs := testing.AllocsPerRun(runs, func() { _ = call() })
	testza.AssertTrue(t, allocs <= budget, "an authorized call allocates %v times, budget %v", allocs, budget)
}

// allowing implements the optional interfaces and allows everything.
type allowing struct{}

func (allowing) Authorize(context.Context, string) error { return nil }

func (allowing) AuthorizeContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

func (allowing) AuthorizeMessage(context.Context, string, any) error { return nil }

// endlessStream always has another message.
type endlessStream struct{ grpc.ServerStream }

func (endlessStream) Context() context.Context { return context.Background() }

func (endlessStream) RecvMsg(any) error { return nil }

// Asking the optional interfaces costs a unary call nothing. A stream pays
// for the wrapper that carries its context and checks its messages, once,
// however many messages it receives.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_OptionalInterfaces(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const (
		runs         = 200
		messages     = 10
		unaryBudget  = 0
		streamBudget = 1
	)

	req := &healthpb.HealthCheckRequest{}

	unary := authgrpc.AuthzUnaryServerInterceptor(allowing{})
	unaryInfo := &grpc.UnaryServerInfo{FullMethod: procCheck}
	unaryHandler := grpc.UnaryHandler(func(context.Context, any) (any, error) { return req, nil })
	allocs := testing.AllocsPerRun(runs, func() { _, _ = unary(context.Background(), req, unaryInfo, unaryHandler) })
	testza.AssertTrue(t, allocs <= unaryBudget, "an authorized unary call allocates %v times, budget %v", allocs, unaryBudget)

	stream := authgrpc.AuthzStreamServerInterceptor(allowing{})
	streamInfo := &grpc.StreamServerInfo{FullMethod: procWatch}
	streamHandler := grpc.StreamHandler(func(_ any, ss grpc.ServerStream) error {
		for range messages {
			if err := ss.RecvMsg(req); err != nil {
				return err //nolint:wrapcheck // test double
			}
		}
		return nil
	})
	allocs = testing.AllocsPerRun(runs, func() { _ = stream(nil, endlessStream{}, streamInfo, streamHandler) })
	testza.AssertTrue(t, allocs <= streamBudget, "an authorized stream of %d messages allocates %v times, budget %v", messages, allocs, streamBudget)
}
