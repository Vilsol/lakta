package authgrpc_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/MarvinJWendt/testza"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

const forbidden = "forbidden"

type resolvedKey struct{}

// resolving is an authorizer with the optional interfaces: it puts what it
// resolved into the context and refuses any request naming the service "forbidden".
type resolving struct{}

func (resolving) Authorize(context.Context, string) error {
	return apperrors.Internal("Authorize was called instead of AuthorizeContext")
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == procList {
		return ctx, apperrors.PermissionDenied("permission denied")
	}
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func (resolving) AuthorizeMessage(ctx context.Context, procedure string, msg any) error {
	if ctx.Value(resolvedKey{}) == nil {
		return apperrors.Internal("AuthorizeMessage did not get the context AuthorizeContext returned")
	}
	if msg.(*healthpb.HealthCheckRequest).GetService() == forbidden { //nolint:forcetypeassert // every test RPC takes a HealthCheckRequest
		return apperrors.PermissionDenied("permission denied").WithCause(fmt.Errorf("%s refuses the message", procedure))
	}
	return nil
}

func resolved(ctx context.Context) string {
	v, _ := ctx.Value(resolvedKey{}).(string)
	return v
}

func callUnary(a resolving, procedure, service string) (string, error) {
	interceptor := authgrpc.AuthzUnaryServerInterceptor(a)
	res, err := interceptor(context.Background(), &healthpb.HealthCheckRequest{Service: service}, &grpc.UnaryServerInfo{FullMethod: procedure},
		func(ctx context.Context, _ any) (any, error) { return resolved(ctx), nil })
	if err != nil {
		return "", err
	}
	return res.(string), nil //nolint:forcetypeassert // the handler above returns a string
}

func TestAuthzUnaryServerInterceptor_ContextAndMessage(t *testing.T) {
	t.Parallel()

	got, err := callUnary(resolving{}, procCheck, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+procCheck, got)

	_, err = callUnary(resolving{}, procList, "")
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	_, err = callUnary(resolving{}, procCheck, forbidden)
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
}

// messageStream hands out one HealthCheckRequest per service, then io.EOF.
type messageStream struct {
	grpc.ServerStream

	services []string
}

func (s *messageStream) Context() context.Context { return context.Background() }

func (s *messageStream) RecvMsg(m any) error {
	if len(s.services) == 0 {
		return io.EOF
	}
	m.(*healthpb.HealthCheckRequest).Service = s.services[0] //nolint:forcetypeassert // the handler below receives HealthCheckRequests
	s.services = s.services[1:]
	return nil
}

// stream runs a handler that receives until EOF and returns the resolved
// value it saw, the messages it received and the error it ended with.
func stream(a resolving, procedure string, services ...string) (string, int, error) {
	var (
		seen     string
		received int
	)
	interceptor := authgrpc.AuthzStreamServerInterceptor(a)
	err := interceptor(nil, &messageStream{services: services}, &grpc.StreamServerInfo{FullMethod: procedure}, func(_ any, ss grpc.ServerStream) error {
		seen = resolved(ss.Context())
		for {
			if err := ss.RecvMsg(new(healthpb.HealthCheckRequest)); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err //nolint:wrapcheck // tests inspect the raw error
			}
			received++
		}
	})
	return seen, received, err
}

func TestAuthzStreamServerInterceptor_ContextAndEveryMessage(t *testing.T) {
	t.Parallel()

	seen, received, err := stream(resolving{}, procWatch, "a", "b", "c")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+procWatch, seen)
	testza.AssertEqual(t, 3, received)

	_, _, err = stream(resolving{}, procList, "a")
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	// A later message is checked too, and the handler never gets it.
	_, received, err = stream(resolving{}, procWatch, "a", forbidden, "c")
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
	testza.AssertEqual(t, 1, received)
}

// An authorizer without the optional interfaces leaves the stream as it was.
func TestAuthzStreamServerInterceptor_PlainAuthorizerKeepsTheStream(t *testing.T) {
	t.Parallel()

	ss := &messageStream{}
	interceptor := authgrpc.AuthzStreamServerInterceptor(authorizerFunc(func(context.Context, string) error { return nil }))
	err := interceptor(nil, ss, &grpc.StreamServerInfo{FullMethod: procWatch}, func(_ any, got grpc.ServerStream) error {
		testza.AssertEqual(t, grpc.ServerStream(ss), got)
		return nil
	})
	testza.AssertNoError(t, err)
}

// On the server module the message check refuses before the handler runs.
func TestWithAuthorizer_OptionalInterfacesOnTheServer(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(resolving{}))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.OK, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertEqual(t, int32(2), reached.Swap(0))

	_, err := client.Check(withScope(t, scopeRead), &healthpb.HealthCheckRequest{Service: forbidden})
	testza.AssertEqual(t, codes.PermissionDenied, status.Code(err))
	testza.AssertEqual(t, int32(0), reached.Load())
}

// mounting records what WithAuthorizer hands it at Init.
type mounting struct {
	calls    []string
	services []grpcserver.MountedService
	err      error
}

var errCovers = errors.New("covers refuses")

func (*mounting) Authorize(context.Context, string) error { return nil }

func (m *mounting) MountedGRPC(_ context.Context, services []grpcserver.MountedService) error {
	m.calls = append(m.calls, "mounted")
	m.services = services
	return m.err
}

func (m *mounting) Covers(context.Context, []string) error {
	m.calls = append(m.calls, "covers")
	return errCovers
}

func TestWithAuthorizer_MountedAuthorizerGetsTheGuardedServicesBeforeCovers(t *testing.T) {
	t.Parallel()

	m := &mounting{}
	err := initError(t,
		local,
		func(c *grpcserver.Config) { c.HealthCheck = true },
		grpcserver.WithService(pingServiceDesc(), struct{}{}),
		authgrpc.WithAuthorizer(m, authgrpc.WithRegistry(testRegistry(t))),
	)
	testza.AssertTrue(t, errors.Is(err, errCovers))

	// The module's own health service is exempt and left out.
	testza.AssertEqual(t, []string{"mounted", "covers"}, m.calls)
	testza.AssertLen(t, m.services, 1)
	testza.AssertEqual(t, "test.v1.PingService", m.services[0].Descriptor.ServiceName)
}

func TestWithAuthorizer_MountedAuthorizerErrorFailsInit(t *testing.T) {
	t.Parallel()

	errRules := errors.New("method Ping has no rule option")
	m := &mounting{err: errRules}
	err := initError(t,
		grpcserver.WithService(pingServiceDesc(), struct{}{}),
		authgrpc.WithAuthorizer(m, authgrpc.WithRegistry(testRegistry(t))),
	)
	testza.AssertTrue(t, errors.Is(err, errRules))
	testza.AssertEqual(t, []string{"mounted"}, m.calls)
}
