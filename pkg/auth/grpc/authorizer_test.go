package authgrpc_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	procCheck = healthpb.Health_Check_FullMethodName
	procList  = healthpb.Health_List_FullMethodName
	procWatch = healthpb.Health_Watch_FullMethodName
	procPing  = "/test.v1.PingService/Ping"

	scopeWatch = "watch"

	loopback = "127.0.0.1"
)

// openHealthServer is an application service that answers every RPC and
// counts the calls that reached it.
type openHealthServer struct {
	healthpb.UnimplementedHealthServer

	reached *atomic.Int32
}

func (s openHealthServer) Check(context.Context, *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	s.reached.Add(1)
	return &healthpb.HealthCheckResponse{}, nil
}

func (s openHealthServer) List(context.Context, *healthpb.HealthListRequest) (*healthpb.HealthListResponse, error) {
	s.reached.Add(1)
	return &healthpb.HealthListResponse{}, nil
}

func (s openHealthServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	s.reached.Add(1)
	return stream.Send(&healthpb.HealthCheckResponse{}) //nolint:wrapcheck // test double
}

// pingServiceDesc is an application service that is not the health service,
// for a server that also serves its own.
func pingServiceDesc() *grpc.ServiceDesc {
	ping := func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(healthpb.HealthCheckRequest)
		if err := dec(in); err != nil {
			return nil, err
		}

		return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: procPing}, func(context.Context, any) (any, error) {
			return &healthpb.HealthCheckResponse{}, nil
		})
	}

	return &grpc.ServiceDesc{
		ServiceName: "test.v1.PingService",
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Ping", Handler: ping}},
	}
}

func healthRules() authz.Rules {
	return authz.Rules{
		procCheck: authz.AnyScope(scopeRead),
		procWatch: authz.AnyScope(scopeWatch),
		procList:  authz.Public(),
	}
}

func local(c *grpcserver.Config) {
	c.Host = loopback
	c.Port = 0
}

// healthServer is a server module serving openHealthServer as an application service.
func healthServer(options ...grpcserver.Option) (*grpcserver.Module, *atomic.Int32) {
	reached := new(atomic.Int32)
	service := grpcserver.WithService(&healthpb.Health_ServiceDesc, openHealthServer{reached: reached})

	return grpcserver.NewModule(append([]grpcserver.Option{local, service}, options...)...), reached
}

// serve runs server with a verifier and returns a connection to it and its log.
func serve(t *testing.T, server *grpcserver.Module, extra ...lakta.Module) (*grpc.ClientConn, *syncBuffer) {
	t.Helper()

	logs := &syncBuffer{}
	slice := testkit.NewSlice(t, server, verifier.NewModule()).With(extra...).WithConfig(verifierSettings())
	testkit.Mock(slice, slog.New(slog.NewJSONHandler(logs, nil))).Start()

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, server).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn, logs
}

func withScope(t *testing.T, scope string) context.Context {
	t.Helper()
	return bearer(t.Context(), signToken(t, []string{scope}, nil))
}

func checkCode(ctx context.Context, client healthpb.HealthClient) codes.Code {
	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
	return status.Code(err)
}

func watchCode(t *testing.T, ctx context.Context, client healthpb.HealthClient) codes.Code {
	t.Helper()

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, err = stream.Recv()

	return status.Code(err)
}

func initError(t *testing.T, options ...grpcserver.Option) error {
	t.Helper()
	return lakta.InitModule(lakta.NewContext(t.Context()), grpcserver.NewModule(options...)) //nolint:wrapcheck // tests assert on the module's own error
}

func TestWithAuthorizer_RulesDecideUnaryAndStreamingCalls(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(healthRules()))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.OK, watchCode(t, withScope(t, scopeWatch), client))
	testza.AssertEqual(t, int32(2), reached.Swap(0))

	testza.AssertEqual(t, codes.PermissionDenied, checkCode(withScope(t, scopeWatch), client))
	testza.AssertEqual(t, codes.PermissionDenied, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.Unauthenticated, checkCode(t.Context(), client))
	testza.AssertEqual(t, codes.Unauthenticated, watchCode(t, t.Context(), client))
	testza.AssertEqual(t, int32(0), reached.Load())
}

func TestWithAuthorizer_RefusalReasonIsLoggedNotSent(t *testing.T) {
	t.Parallel()

	server, _ := healthServer(authgrpc.WithAuthorizer(healthRules()))
	conn, logs := serve(t, server)

	_, err := healthpb.NewHealthClient(conn).Check(withScope(t, scopeWatch), &healthpb.HealthCheckRequest{})
	testza.AssertEqual(t, codes.PermissionDenied, status.Code(err))
	testza.AssertEqual(t, "permission denied", status.Convert(err).Message())
	testza.AssertFalse(t, strings.Contains(status.Convert(err).Proto().String(), "scopes"))

	var line string
	for l := range strings.Lines(logs.String()) {
		if strings.Contains(l, "grpc call failed") {
			line = l
		}
	}
	testza.AssertContains(t, line, `"cause":"caller holds none of the scopes [read]"`)
	testza.AssertContains(t, line, procCheck)
}

func TestWithAuthorizer_PublicProcedureNeedsNoToken(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(healthRules()))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	_, err := client.List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int32(1), reached.Load())

	// A token sent to a public procedure is still verified.
	_, err = client.List(bearer(t.Context(), "garbage.token.value"), &healthpb.HealthListRequest{})
	testza.AssertEqual(t, codes.Unauthenticated, status.Code(err))
}

func TestWithAuthorizer_OptionsOverrideThePublicCheck(t *testing.T) {
	t.Parallel()

	nothing := authgrpc.WithPublic(func(string) bool { return false })
	server, _ := healthServer(authgrpc.WithAuthorizer(healthRules(), nothing))
	conn, _ := serve(t, server)

	_, err := healthpb.NewHealthClient(conn).List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertEqual(t, codes.Unauthenticated, status.Code(err))
}

func TestWithAuthorizer_ProcedureWithoutARuleFailsInit(t *testing.T) {
	t.Parallel()

	rules := healthRules()
	delete(rules, procWatch)

	err := initError(t,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, openHealthServer{}),
		authgrpc.WithAuthorizer(rules, authgrpc.WithRegistry(testRegistry(t))),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no authorization rule for: "+procWatch)
	testza.AssertFalse(t, strings.Contains(err.Error(), procCheck))
}

func TestWithAuthorizer_OwnHealthServiceNeedsNoRule(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(local,
		func(c *grpcserver.Config) { c.HealthCheck = true },
		grpcserver.WithService(pingServiceDesc(), struct{}{}),
		authgrpc.WithAuthorizer(authz.Rules{procPing: authz.Authenticated()}),
	)
	conn, _ := serve(t, server)

	testza.AssertEqual(t, codes.OK, checkCode(t.Context(), healthpb.NewHealthClient(conn)))

	ping := func(ctx context.Context) codes.Code {
		return status.Code(conn.Invoke(ctx, procPing, &healthpb.HealthCheckRequest{}, &healthpb.HealthCheckResponse{}))
	}
	testza.AssertEqual(t, codes.Unauthenticated, ping(t.Context()))
	testza.AssertEqual(t, codes.OK, ping(withScope(t, scopeRead)))
}

// policy is what the authorizer constructors below take from DI.
type policy struct {
	rules  authz.Rules
	builds atomic.Int32
}

func newRules(p *policy) authz.Rules {
	p.builds.Add(1)
	return p.rules
}

func TestWithAuthorizer_ConstructorIsResolvedFromDIAndBuiltOnce(t *testing.T) {
	t.Parallel()

	p := &policy{rules: healthRules()}
	server, _ := healthServer(authgrpc.WithAuthorizer(newRules))
	// Listed after the server: the constructor's parameter orders them.
	conn, _ := serve(t, server, lakta.Provide(func() *policy { return p }))
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, int32(1), p.builds.Load())

	// The auth slot's public check and the authz slot's decision come from that one table.
	_, err := client.List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.PermissionDenied, checkCode(withScope(t, scopeWatch), client))
}

func TestWithAuthorizer_ConstructorIsCheckedForCoverage(t *testing.T) {
	t.Parallel()

	uncovered := func(context.Context) (authz.Authorizer, error) {
		return authz.Rules{procCheck: authz.Authenticated()}, nil
	}

	err := initError(t,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, openHealthServer{}),
		authgrpc.WithAuthorizer(uncovered, authgrpc.WithRegistry(testRegistry(t))),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), procList+", "+procWatch)
}

func TestWithAuthorizer_ConstructorDependenciesAreTheServers(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(authgrpc.WithAuthorizer(newRules, authgrpc.WithRegistry(testRegistry(t))))

	err := lakta.NewRuntime(server).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "authgrpc_test.policy")
}

func TestWithAuthorizer_ConstructorFailureFailsInit(t *testing.T) {
	t.Parallel()

	errPolicy := errors.New("policy unavailable")
	registry := authgrpc.WithRegistry(testRegistry(t))

	err := initError(t, authgrpc.WithAuthorizer(func() (authz.Authorizer, error) { return nil, errPolicy }, registry))
	testza.AssertTrue(t, errors.Is(err, errPolicy))

	err = initError(t, authgrpc.WithAuthorizer(func() authz.Authorizer { return nil }, registry))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no authorizer was built")
}

// authorizerFunc is an Authorizer and nothing more: it has no Covers and no IsPublic.
type authorizerFunc func(ctx context.Context, procedure string) error

func (f authorizerFunc) Authorize(ctx context.Context, procedure string) error {
	return f(ctx, procedure)
}

func TestWithAuthorizer_CustomAuthorizer(t *testing.T) {
	t.Parallel()

	engine := authorizerFunc(func(ctx context.Context, procedure string) error {
		if p, ok := verifier.PrincipalFrom(ctx); !ok || p.Subject != "user-1" {
			return apperrors.Unauthenticated("authentication required")
		}
		if procedure == procWatch {
			return apperrors.PermissionDenied("permission denied").WithCause(errors.New("watching is closed"))
		}
		return nil
	})

	server, reached := healthServer(authgrpc.WithAuthorizer(engine))
	conn, logs := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, int32(1), reached.Swap(0))

	testza.AssertEqual(t, codes.PermissionDenied, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertContains(t, logs.String(), "watching is closed")

	// Nothing is public without IsPublic.
	_, err := client.List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertEqual(t, codes.Unauthenticated, status.Code(err))
	testza.AssertEqual(t, int32(0), reached.Load())
}

func TestWithAuthorizer_AppendsToWhatTheSlotsHold(t *testing.T) {
	t.Parallel()

	var seen atomic.Value
	seen.Store("")

	probe := func(name string) grpcserver.Interceptors {
		record := func(ctx context.Context) {
			if p, ok := verifier.PrincipalFrom(ctx); ok {
				name += ":" + p.Subject
			}
			seen.Store(seen.Load().(string) + " " + name) //nolint:forcetypeassert // only strings are stored
		}

		return grpcserver.Interceptors{
			Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				record(ctx)
				return handler(ctx, req)
			},
			Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
				record(ss.Context())
				return handler(srv, ss)
			},
		}
	}

	server, _ := healthServer(
		grpcserver.WithSlot(grpcserver.SlotAuthz, probe("authz")),
		grpcserver.WithSlot(grpcserver.SlotAuth, probe("auth")),
		authgrpc.WithAuthorizer(healthRules()),
	)
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	// The earlier auth entry runs before the one added: it sees no caller yet,
	// and the added one stops the anonymous call before the authz slot.
	testza.AssertEqual(t, codes.Unauthenticated, checkCode(t.Context(), client))
	testza.AssertEqual(t, " auth", seen.Swap(""))

	// The earlier authz entry runs before the added one refuses.
	testza.AssertEqual(t, codes.PermissionDenied, checkCode(withScope(t, scopeWatch), client))
	testza.AssertEqual(t, " auth authz:user-1", seen.Swap(""))
}

func TestWithAuthorizer_NilAddsNothing(t *testing.T) {
	t.Parallel()

	var none authz.Rules

	for _, v := range []any{nil, none, (*policy)(nil)} {
		c := grpcserver.NewConfig(authgrpc.WithAuthorizer(v))
		testza.AssertLen(t, c.Slots.At(grpcserver.SlotAuth), 0)
		testza.AssertLen(t, c.Slots.At(grpcserver.SlotAuthz), 0)
		testza.AssertLen(t, c.MountedHooks, 0)
	}
}

// A grpc.Server built by hand: the plain authorization interceptors inside
// the plain authentication ones.
func TestAuthzServerInterceptors_OnAPlainServer(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)
	rules := healthRules()
	public := authgrpc.WithPublic(rules.IsPublic)
	reached := new(atomic.Int32)

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			errgrpc.UnaryServerInterceptor(), authgrpc.UnaryServerInterceptor(reg, public), authgrpc.AuthzUnaryServerInterceptor(rules),
		),
		grpc.ChainStreamInterceptor(
			errgrpc.StreamServerInterceptor(), authgrpc.StreamServerInterceptor(reg, public), authgrpc.AuthzStreamServerInterceptor(rules),
		),
	)
	healthpb.RegisterHealthServer(server, openHealthServer{reached: reached})
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.OK, watchCode(t, withScope(t, scopeWatch), client))
	_, err = client.List(t.Context(), &healthpb.HealthListRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int32(3), reached.Swap(0))

	testza.AssertEqual(t, codes.PermissionDenied, checkCode(withScope(t, scopeWatch), client))
	testza.AssertEqual(t, codes.PermissionDenied, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.Unauthenticated, watchCode(t, t.Context(), client))
	testza.AssertEqual(t, int32(0), reached.Load())
}
