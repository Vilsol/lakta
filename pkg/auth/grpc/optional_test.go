package authgrpc_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

const (
	forbidden  = "forbidden"
	procUpload = "/test.v1.UploadService/Upload"
	denied     = "permission denied"
)

type resolvedKey struct{}

// resolving is an authorizer with the optional interfaces: Authorize refuses
// procList, AuthorizeContext puts what it resolved into the context and
// AuthorizeMessage refuses any request naming the service "forbidden".
type resolving struct{}

func (resolving) Authorize(_ context.Context, procedure string) error {
	if procedure == procList {
		return apperrors.PermissionDenied(denied)
	}
	return nil
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == procList {
		return ctx, apperrors.Internal("AuthorizeContext was asked about a call Authorize refused")
	}
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func (resolving) AuthorizeMessage(ctx context.Context, procedure string, msg any) error {
	if ctx.Value(resolvedKey{}) == nil {
		return apperrors.Internal("AuthorizeMessage did not get the context AuthorizeContext returned")
	}
	return refuseForbidden(procedure, msg)
}

func refuseForbidden(procedure string, msg any) error {
	if msg.(*healthpb.HealthCheckRequest).GetService() == forbidden { //nolint:forcetypeassert // every test RPC takes a HealthCheckRequest
		return apperrors.PermissionDenied(denied).WithCause(fmt.Errorf("%s refuses the message", procedure))
	}
	return nil
}

func resolved(ctx context.Context) string {
	v, _ := ctx.Value(resolvedKey{}).(string)
	return v
}

// contextOnly allows every call and answers AuthorizeContext with what it holds.
type contextOnly struct {
	ctx context.Context //nolint:containedctx // the answer under test
	err error
}

func (contextOnly) Authorize(context.Context, string) error { return nil }

func (c contextOnly) AuthorizeContext(context.Context, string) (context.Context, error) {
	return c.ctx, c.err
}

// messageOnly has no AuthorizeContext: its message check runs with the call's context.
type messageOnly struct{}

func (messageOnly) Authorize(context.Context, string) error { return nil }

func (messageOnly) AuthorizeMessage(ctx context.Context, procedure string, msg any) error {
	if resolved(ctx) != "the caller's" {
		return apperrors.Internal("AuthorizeMessage did not get the call's context")
	}
	return refuseForbidden(procedure, msg)
}

// callUnary returns what the handler found in its context.
func callUnary(ctx context.Context, a authz.Authorizer, procedure, service string) (string, error) {
	interceptor := authgrpc.AuthzUnaryServerInterceptor(a)
	res, err := interceptor(ctx, &healthpb.HealthCheckRequest{Service: service}, &grpc.UnaryServerInfo{FullMethod: procedure},
		func(ctx context.Context, _ any) (any, error) { return resolved(ctx), nil })
	if err != nil {
		return "", err
	}
	return res.(string), nil //nolint:forcetypeassert // the handler above returns a string
}

func TestAuthzUnaryServerInterceptor_ContextAndMessage(t *testing.T) {
	t.Parallel()

	got, err := callUnary(t.Context(), resolving{}, procCheck, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+procCheck, got)

	// Authorize runs first, and its refusal is the answer.
	_, err = callUnary(t.Context(), resolving{}, procList, "")
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	_, err = callUnary(t.Context(), resolving{}, procCheck, forbidden)
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
}

func TestAuthzInterceptors_AuthorizeContextMayRefuseAndNilKeepsTheContext(t *testing.T) {
	t.Parallel()

	ctx := context.WithValue(t.Context(), resolvedKey{}, "the caller's")

	_, err := callUnary(ctx, contextOnly{err: apperrors.PermissionDenied(denied)}, procCheck, "")
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	got, err := callUnary(ctx, contextOnly{}, procCheck, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "the caller's", got)

	seen, _, err := stream(ctx, contextOnly{}, procWatch, &messageStream{})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "the caller's", seen)

	_, _, err = stream(ctx, contextOnly{err: apperrors.PermissionDenied(denied)}, procWatch, &messageStream{})
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
}

func TestAuthzInterceptors_MessageAuthorizerAlone(t *testing.T) {
	t.Parallel()

	ctx := context.WithValue(t.Context(), resolvedKey{}, "the caller's")

	_, err := callUnary(ctx, messageOnly{}, procCheck, "")
	testza.AssertNoError(t, err)

	_, err = callUnary(ctx, messageOnly{}, procCheck, forbidden)
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	_, received, err := stream(ctx, messageOnly{}, procWatch, &messageStream{services: []string{"a", "b"}})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, 2, received)

	_, received, err = stream(ctx, messageOnly{}, procWatch, &messageStream{services: []string{"a", forbidden}})
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
	testza.AssertEqual(t, 1, received)
}

var errTransport = errors.New("transport is closing")

// messageStream hands out one HealthCheckRequest per service, then io.EOF.
type messageStream struct {
	grpc.ServerStream

	ctx      context.Context //nolint:containedctx // a ServerStream carries its call's context
	services []string
	// broken is returned once, by the next receive.
	broken error
}

func (s *messageStream) Context() context.Context { return s.ctx }

func (s *messageStream) RecvMsg(m any) error {
	if err := s.broken; err != nil {
		s.broken = nil
		return err
	}
	if len(s.services) == 0 {
		return io.EOF
	}
	m.(*healthpb.HealthCheckRequest).Service = s.services[0] //nolint:forcetypeassert // the handlers below receive HealthCheckRequests
	s.services = s.services[1:]
	return nil
}

// stream runs a handler that receives until an error, which it returns unless
// it is io.EOF, and reports the resolved value and the messages it saw.
func stream(ctx context.Context, a authz.Authorizer, procedure string, ss *messageStream) (string, int, error) {
	var (
		seen     string
		received int
	)
	ss.ctx = ctx
	interceptor := authgrpc.AuthzStreamServerInterceptor(a)
	err := interceptor(nil, ss, &grpc.StreamServerInfo{FullMethod: procedure}, func(_ any, ss grpc.ServerStream) error {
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

// skipping runs a handler that carries on after a receive that failed, and
// returns nil after receives of them.
func skipping(a authz.Authorizer, ss *messageStream, receives int) (int, []error, error) {
	var (
		received int
		failures []error
	)
	ss.ctx = context.Background()
	interceptor := authgrpc.AuthzStreamServerInterceptor(a)
	err := interceptor(nil, ss, &grpc.StreamServerInfo{FullMethod: procWatch}, func(_ any, ss grpc.ServerStream) error {
		for range receives {
			if err := ss.RecvMsg(new(healthpb.HealthCheckRequest)); err != nil {
				failures = append(failures, err)
				continue
			}
			received++
		}
		return nil
	})
	return received, failures, err
}

func TestAuthzStreamServerInterceptor_ContextAndEveryMessage(t *testing.T) {
	t.Parallel()

	seen, received, err := stream(t.Context(), resolving{}, procWatch, &messageStream{services: []string{"a", "b", "c"}})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+procWatch, seen)
	testza.AssertEqual(t, 3, received)

	_, _, err = stream(t.Context(), resolving{}, procList, &messageStream{services: []string{"a"}})
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))

	// A later message is checked too, and the handler never gets it.
	_, received, err = stream(t.Context(), resolving{}, procWatch, &messageStream{services: []string{"a", forbidden, "c"}})
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
	testza.AssertEqual(t, 1, received)
}

// A handler that swallows the refusal cannot carry on with the stream, and
// its nil is not the call's answer.
func TestAuthzStreamServerInterceptor_RefusedMessageRefusesTheCall(t *testing.T) {
	t.Parallel()

	const receives = 4

	ss := &messageStream{services: []string{"a", forbidden, "c", "d"}}
	received, failures, err := skipping(resolving{}, ss, receives)
	testza.AssertEqual(t, apperrors.CodePermissionDenied, apperrors.CodeOf(err))
	testza.AssertEqual(t, 1, received)

	// Every later receive is the same refusal, and reads nothing more.
	testza.AssertLen(t, failures, receives-1)
	for _, failure := range failures {
		testza.AssertTrue(t, failure == err) //nolint:errorlint // the very same error
	}
	testza.AssertEqual(t, []string{"c", "d"}, ss.services)
}

// A receive that fails on its own is not a refusal: it is the handler's to
// deal with, and the stream goes on.
func TestAuthzStreamServerInterceptor_ReceiveErrorsPassThrough(t *testing.T) {
	t.Parallel()

	const receives = 4

	received, failures, err := skipping(resolving{}, &messageStream{services: []string{"a", "b"}, broken: errTransport}, receives)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, 2, received)
	testza.AssertEqual(t, []error{errTransport, io.EOF}, failures)
}

// An authorizer without the optional interfaces leaves the stream as it was.
func TestAuthzStreamServerInterceptor_PlainAuthorizerKeepsTheStream(t *testing.T) {
	t.Parallel()

	ss := &messageStream{ctx: t.Context()}
	interceptor := authgrpc.AuthzStreamServerInterceptor(authorizerFunc(func(context.Context, string) error { return nil }))
	err := interceptor(nil, ss, &grpc.StreamServerInfo{FullMethod: procWatch}, func(_ any, got grpc.ServerStream) error {
		testza.AssertEqual(t, grpc.ServerStream(ss), got)
		return nil
	})
	testza.AssertNoError(t, err)
}

func watchService(t *testing.T, ctx context.Context, client healthpb.HealthClient, service string) codes.Code {
	t.Helper()

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{Service: service})
	testza.AssertNil(t, err)
	_, err = stream.Recv()

	return status.Code(err)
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
	testza.AssertEqual(t, codes.PermissionDenied, watchService(t, withScope(t, scopeRead), client, forbidden))
	testza.AssertEqual(t, int32(0), reached.Load())
}

// tenant is a rule table that also hands the handler something.
type tenant struct{ authz.Rules }

func (tenant) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func TestWithAuthorizer_RulesStayInForceBesideAuthorizeContext(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(tenant{healthRules()}))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, int32(1), reached.Swap(0))

	testza.AssertEqual(t, codes.PermissionDenied, checkCode(withScope(t, scopeWatch), client))
	testza.AssertEqual(t, codes.PermissionDenied, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertEqual(t, int32(0), reached.Load())
}

// uploadServiceDesc is a bidi stream whose handler carries on after a receive
// that failed and ends the call with nil.
func uploadServiceDesc(received *atomic.Int32) *grpc.ServiceDesc {
	const receives = 3

	upload := func(_ any, stream grpc.ServerStream) error {
		for range receives {
			if stream.RecvMsg(new(healthpb.HealthCheckRequest)) == nil {
				received.Add(1)
			}
		}
		return nil
	}

	return &grpc.ServiceDesc{
		ServiceName: "test.v1.UploadService",
		HandlerType: (*any)(nil),
		Streams:     []grpc.StreamDesc{{StreamName: "Upload", Handler: upload, ClientStreams: true, ServerStreams: true}},
	}
}

func TestWithAuthorizer_RefusedMessageRefusesTheCallOnTheServer(t *testing.T) {
	t.Parallel()

	var received atomic.Int32
	server := grpcserver.NewModule(local, grpcserver.WithService(uploadServiceDesc(&received), struct{}{}), authgrpc.WithAuthorizer(resolving{}))
	conn, _ := serve(t, server)

	upload := func(services ...string) codes.Code {
		stream, err := conn.NewStream(withScope(t, scopeRead), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, procUpload)
		testza.AssertNil(t, err)
		for _, service := range services {
			testza.AssertNil(t, stream.SendMsg(&healthpb.HealthCheckRequest{Service: service}))
		}
		testza.AssertNil(t, stream.CloseSend())

		err = stream.RecvMsg(new(healthpb.HealthCheckResponse))
		if errors.Is(err, io.EOF) {
			return codes.OK
		}
		return status.Code(err)
	}

	testza.AssertEqual(t, codes.OK, upload("a", "b", "c"))
	testza.AssertEqual(t, int32(3), received.Swap(0))

	testza.AssertEqual(t, codes.PermissionDenied, upload("a", forbidden, "c"))
	testza.AssertEqual(t, int32(1), received.Load())
}

// failing is a message check that breaks instead of answering.
type failing struct{}

func (failing) Authorize(context.Context, string) error { return nil }

func (failing) AuthorizeMessage(context.Context, string, any) error {
	return errors.New("policy store unreachable at 10.0.0.7") //nolint:err113 // the failure under test is not an AppError
}

// An error that is not an AppError is a failure: the caller gets INTERNAL
// without its text, and the handler does not run.
func TestWithAuthorizer_MessageCheckFailureIsInternalAndOpaque(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(failing{}))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	_, err := client.Check(withScope(t, scopeRead), &healthpb.HealthCheckRequest{})
	testza.AssertEqual(t, codes.Internal, status.Code(err))
	testza.AssertNotContains(t, status.Convert(err).Message(), "policy store")

	stream, err := client.Watch(withScope(t, scopeRead), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, err = stream.Recv()
	testza.AssertEqual(t, codes.Internal, status.Code(err))
	testza.AssertNotContains(t, status.Convert(err).Message(), "policy store")

	testza.AssertEqual(t, int32(0), reached.Load())
}

// openCheck takes Check without a token and still checks its message.
type openCheck struct{}

func (openCheck) Authorize(context.Context, string) error { return nil }

func (openCheck) IsPublic(procedure string) bool { return procedure == procCheck }

func (openCheck) AuthorizeMessage(_ context.Context, procedure string, msg any) error {
	return refuseForbidden(procedure, msg)
}

func TestWithAuthorizer_MessageCheckOnAPublicProcedure(t *testing.T) {
	t.Parallel()

	server, reached := healthServer(authgrpc.WithAuthorizer(openCheck{}))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(t.Context(), client))
	testza.AssertEqual(t, int32(1), reached.Swap(0))

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{Service: forbidden})
	testza.AssertEqual(t, codes.PermissionDenied, status.Code(err))
	testza.AssertEqual(t, codes.Unauthenticated, watchCode(t, t.Context(), client))
	testza.AssertEqual(t, int32(0), reached.Load())
}

// countingStream counts the messages a later slot gets to see.
type countingStream struct {
	grpc.ServerStream

	seen *atomic.Int32
}

func (s countingStream) RecvMsg(m any) error {
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err //nolint:wrapcheck // test double
	}
	s.seen.Add(1)
	return nil
}

// The authorizer runs before the validate slot: a refused message is never validated.
func TestWithAuthorizer_MessageCheckRunsBeforeTheValidateSlot(t *testing.T) {
	t.Parallel()

	var validated atomic.Int32
	validate := grpcserver.Interceptors{
		Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			validated.Add(1)
			return handler(ctx, req)
		},
		Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			return handler(srv, countingStream{ServerStream: ss, seen: &validated})
		},
	}

	server, _ := healthServer(authgrpc.WithAuthorizer(resolving{}), grpcserver.WithSlot(grpcserver.SlotValidate, validate))
	conn, _ := serve(t, server)
	client := healthpb.NewHealthClient(conn)

	testza.AssertEqual(t, codes.OK, checkCode(withScope(t, scopeRead), client))
	testza.AssertEqual(t, codes.OK, watchCode(t, withScope(t, scopeRead), client))
	testza.AssertEqual(t, int32(2), validated.Swap(0))

	_, err := client.Check(withScope(t, scopeRead), &healthpb.HealthCheckRequest{Service: forbidden})
	testza.AssertEqual(t, codes.PermissionDenied, status.Code(err))
	testza.AssertEqual(t, codes.PermissionDenied, watchService(t, withScope(t, scopeRead), client, forbidden))
	testza.AssertEqual(t, int32(0), validated.Load())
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
