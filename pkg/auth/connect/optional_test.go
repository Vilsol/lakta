package authconnect_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	authconnect "github.com/Vilsol/lakta/pkg/auth/connect"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	uploadRPC = "/test.Svc/Upload"
	forbidden = "forbidden"
)

type resolvedKey struct{}

// resolving is an authorizer with the optional interfaces: it puts what it
// resolved into the context and refuses any message that says "forbidden".
type resolving struct{}

func (resolving) Authorize(context.Context, string) error {
	return apperrors.Internal("Authorize was called instead of AuthorizeContext")
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == privateRPC {
		return ctx, apperrors.PermissionDenied("permission denied")
	}
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func (resolving) AuthorizeMessage(ctx context.Context, procedure string, msg any) error {
	if ctx.Value(resolvedKey{}) == nil {
		return apperrors.Internal("AuthorizeMessage did not get the context AuthorizeContext returned")
	}
	if msg.(*wrapperspb.StringValue).GetValue() == forbidden { //nolint:forcetypeassert // every test RPC takes a StringValue
		return apperrors.PermissionDenied("permission denied").WithCause(fmt.Errorf("%s refuses the message", procedure))
	}
	return nil
}

func resolved(ctx context.Context) string {
	v, _ := ctx.Value(resolvedKey{}).(string)
	return v
}

func echoResolved(ctx context.Context, _ *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	return connect.NewResponse(wrapperspb.String(resolved(ctx))), nil
}

func streamResolved(ctx context.Context, _ *connect.Request[wrapperspb.StringValue], s *connect.ServerStream[wrapperspb.StringValue]) error {
	return s.Send(wrapperspb.String(resolved(ctx))) //nolint:wrapcheck // test double
}

// upload answers with the resolved value and the number of messages it received.
func upload(ctx context.Context, s *connect.ClientStream[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	n := 0
	for s.Receive() {
		n++
	}
	if err := s.Err(); err != nil {
		return nil, err //nolint:wrapcheck // test double
	}
	return connect.NewResponse(wrapperspb.String(resolved(ctx) + " " + strconv.Itoa(n))), nil
}

func serveResolving(t *testing.T) string {
	t.Helper()

	opts := connect.WithInterceptors(connectmod.NewErrorBoundary(nil), authconnect.AuthzInterceptor(resolving{}))
	mux := http.NewServeMux()
	mux.Handle(privateRPC, connect.NewUnaryHandler(privateRPC, echoResolved, opts))
	mux.Handle(publicRPC, connect.NewUnaryHandler(publicRPC, echoResolved, opts))
	mux.Handle(streamRPC, connect.NewServerStreamHandler(streamRPC, streamResolved, opts))
	mux.Handle(uploadRPC, connect.NewClientStreamHandler(uploadRPC, upload, opts))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv.URL
}

func unary(t *testing.T, base, procedure, value string) (string, error) {
	t.Helper()

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+procedure)
	res, err := client.CallUnary(t.Context(), connect.NewRequest(wrapperspb.String(value)))
	if err != nil {
		return "", err //nolint:wrapcheck // tests inspect the raw error
	}
	return res.Msg.GetValue(), nil
}

func TestAuthzInterceptor_ContextAuthorizerSetsTheHandlersContext(t *testing.T) {
	t.Parallel()

	base := serveResolving(t)

	got, err := unary(t, base, publicRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+publicRPC, got)

	_, err = unary(t, base, privateRPC, "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+streamRPC)
	s, err := client.CallServerStream(t.Context(), connect.NewRequest(wrapperspb.String("")))
	testza.AssertNoError(t, err)
	defer func() { _ = s.Close() }()
	testza.AssertTrue(t, s.Receive())
	testza.AssertEqual(t, "resolved "+streamRPC, s.Msg().GetValue())
}

func TestAuthzInterceptor_MessageAuthorizerSeesTheUnaryRequest(t *testing.T) {
	t.Parallel()

	base := serveResolving(t)

	got, err := unary(t, base, publicRPC, "fine")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+publicRPC, got)

	_, err = unary(t, base, publicRPC, forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "refuses the message")
}

func TestAuthzInterceptor_MessageAuthorizerSeesEveryStreamedMessage(t *testing.T) {
	t.Parallel()

	base := serveResolving(t)
	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+uploadRPC)

	send := func(values ...string) (string, error) {
		s := client.CallClientStream(t.Context())
		for _, v := range values {
			testza.AssertNoError(t, s.Send(wrapperspb.String(v)))
		}
		res, err := s.CloseAndReceive()
		if err != nil {
			return "", err //nolint:wrapcheck // tests inspect the raw error
		}
		return res.Msg.GetValue(), nil
	}

	got, err := send("a", "b", "c")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+uploadRPC+" 3", got)

	// A later message is checked too, not only the first.
	_, err = send("a", "b", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	// So is the single request of a server stream.
	stream := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+streamRPC)
	s, err := stream.CallServerStream(t.Context(), connect.NewRequest(wrapperspb.String(forbidden)))
	testza.AssertNoError(t, err)
	defer func() { _ = s.Close() }()
	testza.AssertFalse(t, s.Receive())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(s.Err()))
}

// The module's authz slot calls AuthorizeContext too (Authorize would fail
// every call), and the handler still sees the caller the auth slot stashed.
func TestWithAuthorizer_CallsAuthorizeContext(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(resolving{}))

	got, err := call(t, e.base, publicRPC, e.token())
	testza.AssertNoError(t, err)
	testza.AssertContains(t, got, "user-1")

	_, err = call(t, e.base, privateRPC, e.token())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// mounting records what WithAuthorizer hands it at Init.
type mounting struct {
	mu       sync.Mutex
	calls    []string
	services []connectmod.MountedService
	err      error
}

var errCovers = stderrors.New("covers refuses")

func (*mounting) Authorize(context.Context, string) error { return nil }

func (m *mounting) Mounted(_ context.Context, services []connectmod.MountedService) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "mounted")
	m.services = services
	return m.err
}

func (m *mounting) Covers(context.Context, []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "covers")
	return errCovers
}

func TestWithAuthorizer_MountedAuthorizerGetsTheChainedServicesBeforeCovers(t *testing.T) {
	t.Parallel()

	health := http.NewServeMux()
	health.Handle(healthRPC, connect.NewUnaryHandler(healthRPC, whoami))

	m := &mounting{}
	err := initError(t,
		authconnect.WithAuthorizer(m, authconnect.WithRegistry(&verifier.Registry{})),
		connectmod.WithUnprotectedHandler("/test.Health/", health),
	)
	testza.AssertTrue(t, stderrors.Is(err, errCovers))

	m.mu.Lock()
	defer m.mu.Unlock()
	testza.AssertEqual(t, []string{"mounted", "covers"}, m.calls)
	testza.AssertLen(t, m.services, 1)
	testza.AssertEqual(t, "test.Svc", string(m.services[0].Descriptor.FullName()))
	testza.AssertEqual(t, 3, m.services[0].Descriptor.Methods().Len())
}

func TestWithAuthorizer_MountedAuthorizerErrorFailsInit(t *testing.T) {
	t.Parallel()

	errRules := stderrors.New("method Private has no rule option")
	m := &mounting{err: errRules}
	err := initError(t, authconnect.WithAuthorizer(m, authconnect.WithRegistry(&verifier.Registry{})))
	testza.AssertTrue(t, stderrors.Is(err, errRules))

	m.mu.Lock()
	defer m.mu.Unlock()
	testza.AssertEqual(t, []string{"mounted"}, m.calls)
}
