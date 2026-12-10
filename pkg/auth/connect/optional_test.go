package authconnect_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authconnect "github.com/Vilsol/lakta/pkg/auth/connect"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	uploadRPC = "/test.Svc/Upload"
	bidiRPC   = "/test.Svc/Bidi"
	forbidden = "forbidden"
	denied    = "permission denied"
)

type (
	stringClient = connect.Client[wrapperspb.StringValue, wrapperspb.StringValue]
	bidiStream   = connect.BidiStream[wrapperspb.StringValue, wrapperspb.StringValue]
)

type resolvedKey struct{}

// resolving is an authorizer with the optional interfaces: Authorize refuses
// privateRPC, AuthorizeContext puts what it resolved into the context and
// AuthorizeMessage refuses any message that says "forbidden".
type resolving struct{}

func (resolving) Authorize(_ context.Context, procedure string) error {
	if procedure == privateRPC {
		return apperrors.PermissionDenied(denied)
	}
	return nil
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == privateRPC {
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
	if msg.(*wrapperspb.StringValue).GetValue() == forbidden { //nolint:forcetypeassert // every test RPC takes a StringValue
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

// messageOnly has no AuthorizeContext.
type messageOnly struct{}

func (messageOnly) Authorize(context.Context, string) error { return nil }

func (messageOnly) AuthorizeMessage(_ context.Context, procedure string, msg any) error {
	return refuseForbidden(procedure, msg)
}

// failing is a message check that breaks instead of answering.
type failing struct{}

func (failing) Authorize(context.Context, string) error { return nil }

func (failing) AuthorizeMessage(context.Context, string, any) error {
	return stderrors.New("policy store unreachable at 10.0.0.7") //nolint:err113 // the failure under test is not an AppError
}

// service counts the calls that reached its handlers.
type service struct {
	reached atomic.Int32
	// receives is how many messages bidi tries to receive.
	receives int
}

func (s *service) echo(ctx context.Context, _ *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	s.reached.Add(1)
	if ctx == nil {
		return nil, apperrors.Internal("the handler got a nil context")
	}
	return connect.NewResponse(wrapperspb.String(resolved(ctx))), nil
}

func (s *service) stream(ctx context.Context, _ *connect.Request[wrapperspb.StringValue], out *connect.ServerStream[wrapperspb.StringValue]) error {
	s.reached.Add(1)
	return out.Send(wrapperspb.String(resolved(ctx))) //nolint:wrapcheck // test double
}

// upload answers with the resolved value and the number of messages it received.
func (s *service) upload(ctx context.Context, in *connect.ClientStream[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	n := 0
	for in.Receive() {
		n++
	}
	if err := in.Err(); err != nil {
		return nil, err //nolint:wrapcheck // test double
	}
	return connect.NewResponse(wrapperspb.String(resolved(ctx) + " " + strconv.Itoa(n))), nil
}

// forgetful is upload without the look at in.Err().
func (s *service) forgetful(_ context.Context, in *connect.ClientStream[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
	for in.Receive() {
		s.reached.Add(1)
	}
	return connect.NewResponse(wrapperspb.String("stored")), nil
}

// bidi carries on after a receive that failed and ends the call with nil.
func (s *service) bidi(_ context.Context, stream *bidiStream) error {
	for range s.receives {
		if _, err := stream.Receive(); err == nil {
			s.reached.Add(1)
		}
	}
	return nil
}

// servePlain serves the handlers behind AuthzInterceptor(a), without a lakta
// module, over HTTP/2 so that bidi streams work.
func servePlain(t *testing.T, a authz.Authorizer, s *service) (*http.Client, string) {
	t.Helper()

	opts := connect.WithInterceptors(connectmod.NewErrorBoundary(nil), authconnect.AuthzInterceptor(a))
	mux := http.NewServeMux()
	mux.Handle(privateRPC, connect.NewUnaryHandler(privateRPC, s.echo, opts))
	mux.Handle(publicRPC, connect.NewUnaryHandler(publicRPC, s.echo, opts))
	mux.Handle(streamRPC, connect.NewServerStreamHandler(streamRPC, s.stream, opts))
	mux.Handle(uploadRPC, connect.NewClientStreamHandler(uploadRPC, s.upload, opts))
	mux.Handle(uploadRPC+"Forgetful", connect.NewClientStreamHandler(uploadRPC+"Forgetful", s.forgetful, opts))
	mux.Handle(bidiRPC, connect.NewBidiStreamHandler(bidiRPC, s.bidi, opts))

	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv.Client(), srv.URL
}

// send calls a unary procedure with value and, when token is set, as its bearer.
func send(t *testing.T, client *http.Client, url, token, value string) (string, error) {
	t.Helper()

	req := connect.NewRequest(wrapperspb.String(value))
	if token != "" {
		req.Header().Set("Authorization", "Bearer "+token)
	}
	res, err := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](client, url).CallUnary(t.Context(), req)
	if err != nil {
		return "", err //nolint:wrapcheck // tests inspect the raw error
	}
	return res.Msg.GetValue(), nil
}

// receive calls a server-streaming procedure with value and returns its first message.
func receive(t *testing.T, client *http.Client, url, token, value string) (string, error) {
	t.Helper()

	req := connect.NewRequest(wrapperspb.String(value))
	if token != "" {
		req.Header().Set("Authorization", "Bearer "+token)
	}
	s, err := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](client, url).CallServerStream(t.Context(), req)
	testza.AssertNoError(t, err)
	defer func() { _ = s.Close() }()

	if !s.Receive() {
		return "", s.Err() //nolint:wrapcheck // tests inspect the raw error
	}
	return s.Msg().GetValue(), nil
}

// uploadAll sends values on a client stream and returns its answer.
func uploadAll(t *testing.T, client *stringClient, values ...string) (string, error) {
	t.Helper()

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

func TestAuthzInterceptor_ContextAuthorizerSetsTheHandlersContext(t *testing.T) {
	t.Parallel()

	s := &service{}
	client, base := servePlain(t, resolving{}, s)

	got, err := send(t, client, base+publicRPC, "", "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+publicRPC, got)

	got, err = receive(t, client, base+streamRPC, "", "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+streamRPC, got)
	testza.AssertEqual(t, int32(2), s.reached.Swap(0))

	// Authorize runs first, and its refusal is the answer.
	_, err = send(t, client, base+privateRPC, "", "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, int32(0), s.reached.Load())
}

func TestAuthzInterceptor_AuthorizeContextMayRefuseAndNilKeepsTheContext(t *testing.T) {
	t.Parallel()

	s := &service{}
	client, base := servePlain(t, contextOnly{err: apperrors.PermissionDenied(denied)}, s)

	_, err := send(t, client, base+publicRPC, "", "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	_, err = receive(t, client, base+streamRPC, "", "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, int32(0), s.reached.Load())

	client, base = servePlain(t, contextOnly{}, s)

	_, err = send(t, client, base+publicRPC, "", "")
	testza.AssertNoError(t, err)
	_, err = receive(t, client, base+streamRPC, "", "")
	testza.AssertNoError(t, err)
}

func TestAuthzInterceptor_MessageAuthorizerSeesTheUnaryRequest(t *testing.T) {
	t.Parallel()

	client, base := servePlain(t, resolving{}, &service{})

	got, err := send(t, client, base+publicRPC, "", "fine")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+publicRPC, got)

	_, err = send(t, client, base+publicRPC, "", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "refuses the message")
}

func TestAuthzInterceptor_MessageAuthorizerSeesEveryStreamedMessage(t *testing.T) {
	t.Parallel()

	httpClient, base := servePlain(t, resolving{}, &service{})
	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](httpClient, base+uploadRPC)

	got, err := uploadAll(t, client, "a", "b", "c")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "resolved "+uploadRPC+" 3", got)

	// A later message is checked too, not only the first.
	_, err = uploadAll(t, client, "a", "b", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	// So is the single request of a server stream.
	_, err = receive(t, httpClient, base+streamRPC, "", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// A handler that swallows the refusal cannot carry on with the stream, and
// its nil is not the call's answer.
func TestAuthzInterceptor_RefusedMessageRefusesTheCall(t *testing.T) {
	t.Parallel()

	const receives = 4

	s := &service{receives: receives}
	httpClient, base := servePlain(t, resolving{}, s)

	forgetful := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](httpClient, base+uploadRPC+"Forgetful")
	got, err := uploadAll(t, forgetful, "a", "b", "c")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "stored", got)
	testza.AssertEqual(t, int32(3), s.reached.Swap(0))

	_, err = uploadAll(t, forgetful, "a", forbidden, "c")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, int32(1), s.reached.Swap(0))

	bidi := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](httpClient, base+bidiRPC).CallBidiStream(t.Context())
	for _, v := range []string{"a", forbidden, "c", "d"} {
		testza.AssertNoError(t, bidi.Send(wrapperspb.String(v)))
	}
	testza.AssertNoError(t, bidi.CloseRequest())
	_, err = bidi.Receive()
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, int32(1), s.reached.Load())
}

func TestAuthzInterceptor_MessageAuthorizerAlone(t *testing.T) {
	t.Parallel()

	httpClient, base := servePlain(t, messageOnly{}, &service{})

	_, err := send(t, httpClient, base+publicRPC, "", "fine")
	testza.AssertNoError(t, err)
	_, err = send(t, httpClient, base+publicRPC, "", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](httpClient, base+uploadRPC)
	got, err := uploadAll(t, client, "a", "b")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, " 2", got)
	_, err = uploadAll(t, client, "a", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// An error that is not an AppError is a failure: the caller gets INTERNAL
// without its text, and the handler does not run.
func TestAuthzInterceptor_MessageCheckFailureIsInternalAndOpaque(t *testing.T) {
	t.Parallel()

	s := &service{}
	httpClient, base := servePlain(t, failing{}, s)

	_, err := send(t, httpClient, base+publicRPC, "", "")
	testza.AssertEqual(t, connect.CodeInternal, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "policy store")

	_, err = receive(t, httpClient, base+streamRPC, "", "")
	testza.AssertEqual(t, connect.CodeInternal, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "policy store")

	_, err = uploadAll(t, connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](httpClient, base+uploadRPC), "a")
	testza.AssertEqual(t, connect.CodeInternal, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "policy store")

	testza.AssertEqual(t, int32(0), s.reached.Load())
}

// The module's authz slot asks the optional interfaces too, and the handler
// still sees the caller the auth slot stashed.
func TestWithAuthorizer_OptionalInterfacesOnTheServer(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(resolving{}))

	got, err := send(t, http.DefaultClient, e.base+publicRPC, e.token(), "fine")
	testza.AssertNoError(t, err)
	testza.AssertContains(t, got, "user-1")
	_, err = receive(t, http.DefaultClient, e.base+streamRPC, e.token(), "fine")
	testza.AssertNoError(t, err)

	_, err = send(t, http.DefaultClient, e.base+privateRPC, e.token(), "fine")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	_, err = send(t, http.DefaultClient, e.base+publicRPC, e.token(), forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	_, err = receive(t, http.DefaultClient, e.base+streamRPC, e.token(), forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

// tenant is a rule table that also hands the handler something.
type tenant struct{ authz.Rules }

func (tenant) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func TestWithAuthorizer_RulesStayInForceBesideAuthorizeContext(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(tenant{rules()}))

	_, err := call(t, e.base, privateRPC, e.scoped(readScope))
	testza.AssertNoError(t, err)

	_, err = call(t, e.base, privateRPC, e.scoped(watchScope))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(stream(t, e.base, e.scoped(readScope))))
}

// openPublic takes publicRPC without a token and still checks its message.
type openPublic struct{}

func (openPublic) Authorize(context.Context, string) error { return nil }

func (openPublic) IsPublic(procedure string) bool { return procedure == publicRPC }

func (openPublic) AuthorizeMessage(_ context.Context, procedure string, msg any) error {
	return refuseForbidden(procedure, msg)
}

func TestWithAuthorizer_MessageCheckOnAPublicProcedure(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(openPublic{}))

	got, err := send(t, http.DefaultClient, e.base+publicRPC, "", "fine")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)

	_, err = send(t, http.DefaultClient, e.base+publicRPC, "", forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	_, err = send(t, http.DefaultClient, e.base+privateRPC, "", "fine")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

// The authorizer runs before the validate slot: a refused message is never validated.
func TestWithAuthorizer_MessageCheckRunsBeforeTheValidateSlot(t *testing.T) {
	t.Parallel()

	var validated atomic.Int32
	validate := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			validated.Add(1)
			return next(ctx, req)
		}
	})

	e := startWith(t, true, authconnect.WithAuthorizer(resolving{}), connectmod.WithSlot(connectmod.SlotValidate, validate))

	_, err := send(t, http.DefaultClient, e.base+publicRPC, e.token(), "fine")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, int32(1), validated.Swap(0))

	_, err = send(t, http.DefaultClient, e.base+publicRPC, e.token(), forbidden)
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertEqual(t, int32(0), validated.Load())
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

func (m *mounting) MountedConnect(_ context.Context, services []connectmod.MountedService) error {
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
