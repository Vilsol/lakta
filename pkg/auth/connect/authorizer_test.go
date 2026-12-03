package authconnect_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authconnect "github.com/Vilsol/lakta/pkg/auth/connect"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	healthRPC  = "/test.Health/Check"
	readScope  = "notes:read"
	watchScope = "notes:watch"
)

func rules() authz.Rules {
	return authz.Rules{
		privateRPC: authz.AnyScope(readScope),
		publicRPC:  authz.Public(),
		streamRPC:  authz.AnyScope(watchScope),
	}
}

// scoped signs a token holding scope.
func scoped(jwks *testkit.JWKS, scope string) string {
	c := claims(jwks)
	c["scope"] = scope
	return jwks.Sign(c)
}

func (e *env) scoped(scope string) string { return scoped(e.jwks, scope) }

// stream opens streamRPC and returns the error it ended with before its first message, if any.
func stream(t *testing.T, base, token string) error {
	t.Helper()

	client := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](http.DefaultClient, base+streamRPC)
	req := connect.NewRequest(wrapperspb.String(""))
	req.Header().Set("Authorization", "Bearer "+token)

	s, err := client.CallServerStream(t.Context(), req)
	testza.AssertNil(t, err)
	defer func() { _ = s.Close() }()

	if s.Receive() {
		return nil
	}
	return s.Err() //nolint:wrapcheck // tests inspect the raw error
}

// initError runs a server with opts and no verifier module, and returns what Init failed with.
func initError(t *testing.T, opts ...connectmod.Option) error {
	t.Helper()

	m := connectmod.NewModule(append([]connectmod.Option{
		func(c *connectmod.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		connectmod.WithService(testService),
	}, opts...)...)

	return lakta.NewRuntime(m).RunContext(t.Context()) //nolint:wrapcheck // tests inspect the raw error
}

// denyProcedure rejects one procedure, unary or streamed, and counts the calls it saw.
type denyProcedure struct {
	procedure string
	calls     *atomic.Int32
}

func (d denyProcedure) check(procedure string) error {
	if d.calls != nil {
		d.calls.Add(1)
	}
	if procedure == d.procedure {
		return connect.NewError(connect.CodePermissionDenied, nil)
	}
	return nil
}

func (d denyProcedure) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if err := d.check(req.Spec().Procedure); err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (denyProcedure) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (d denyProcedure) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if err := d.check(conn.Spec().Procedure); err != nil {
			return err
		}
		return next(ctx, conn)
	}
}

// engine stands in for a policy engine: an Authorizer that is not a rule
// table, so it has no Covers and no IsPublic.
type engine struct {
	denied string
}

func (e *engine) Authorize(_ context.Context, procedure string) error {
	if procedure == e.denied {
		return apperrors.PermissionDenied("permission denied").WithCause(fmt.Errorf("policy refuses %s", procedure))
	}
	return nil
}

// policy is the dependency the authorizer constructors take from DI.
type policy struct {
	built atomic.Int32
}

func newPolicy() *policy { return &policy{} }

func newRules(p *policy) authz.Authorizer { //nolint:ireturn // the shape WithAuthorizer takes
	p.built.Add(1)
	return rules()
}

func TestWithAuthorizer_RulesAllowRefuseAndLetPublicThrough(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(rules()))

	got, err := call(t, e.base, publicRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)

	_, err = call(t, e.base, privateRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	got, err = call(t, e.base, privateRPC, e.scoped(readScope))
	testza.AssertNoError(t, err)
	testza.AssertContains(t, got, "user-1")

	_, err = call(t, e.base, privateRPC, e.scoped(watchScope))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), readScope)
	testza.AssertContains(t, e.logs.String(), "caller holds none of the scopes ["+readScope+"]")
}

func TestWithAuthorizer_CoversStreams(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(rules()))

	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(stream(t, e.base, e.scoped(readScope))))
	testza.AssertNil(t, stream(t, e.base, e.scoped(watchScope)))
}

func TestWithAuthorizer_ProcedureWithoutRuleFailsInit(t *testing.T) {
	t.Parallel()

	table := rules()
	delete(table, streamRPC)

	err := initError(t, authconnect.WithAuthorizer(table, authconnect.WithRegistry(&verifier.Registry{})))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no authorization rule for: "+streamRPC+" (")
}

func TestWithAuthorizer_PrefixRuleCoversTheService(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(authz.Rules{"/test.Svc/*": authz.Authenticated()}))

	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	_, err = call(t, e.base, publicRPC, e.token())
	testza.AssertNoError(t, err)
}

// A service mounted outside the slots never reaches the authorizer, so the
// table does not have to mention it.
func TestWithAuthorizer_UnprotectedHandlerNeedsNoRule(t *testing.T) {
	t.Parallel()

	health := http.NewServeMux()
	health.Handle(healthRPC, connect.NewUnaryHandler(healthRPC, whoami))

	e := startWith(t, true,
		authconnect.WithAuthorizer(rules()),
		connectmod.WithUnprotectedHandler("/test.Health/", health),
		connectmod.WithRequiredSlots(connectmod.SlotAuth, connectmod.SlotAuthz),
	)

	got, err := call(t, e.base, healthRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)
}

func TestWithAuthorizer_ConstructorIsResolvedFromDIAndBuiltOnce(t *testing.T) {
	t.Parallel()

	p := newPolicy()
	// The policy is listed after the server: the constructor's parameter orders them.
	e := startModules(t, true, []lakta.Module{lakta.Provide(func() *policy { return p })}, authconnect.WithAuthorizer(newRules))

	testza.AssertEqual(t, int32(1), p.built.Load())

	// The auth slot, the authz slot and the coverage check share that one table.
	got, err := call(t, e.base, publicRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)

	_, err = call(t, e.base, privateRPC, e.scoped(watchScope))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	_, err = call(t, e.base, privateRPC, e.scoped(readScope))
	testza.AssertNoError(t, err)
}

func TestWithAuthorizer_ConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(authconnect.WithAuthorizer(newRules, authconnect.WithRegistry(&verifier.Registry{})))
	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, stderrors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "policy")
}

func TestWithAuthorizer_OptionalConstructorParameterIsNotRequired(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(authconnect.WithAuthorizer(
		func(lakta.Optional[*policy]) authz.Authorizer { return rules() },
		authconnect.WithRegistry(&verifier.Registry{}),
	))
	testza.AssertNil(t, lakta.NewRuntime(m).Validate())
}

func TestWithAuthorizer_CustomAuthorizerNeedsNoCoverageAndHasNoPublicProcedures(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(&engine{denied: privateRPC}))

	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	got, err := call(t, e.base, publicRPC, e.token())
	testza.AssertNoError(t, err)
	testza.AssertContains(t, got, "user-1")

	_, err = call(t, e.base, privateRPC, e.token())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
	testza.AssertNotContains(t, err.Error(), "policy refuses")
	testza.AssertContains(t, e.logs.String(), "policy refuses "+privateRPC)
}

func TestWithAuthorizer_PublicOptionOverridesTheAuthorizer(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(rules(), authconnect.WithPublic(func(string) bool { return false })))

	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestWithAuthorizer_AppendsToWhatTheSlotsHold(t *testing.T) {
	t.Parallel()

	var before, after atomic.Int32
	e := startWith(t, true,
		connectmod.WithSlot(connectmod.SlotAuth, denyProcedure{calls: &before}),
		connectmod.WithSlot(connectmod.SlotAuthz, denyProcedure{procedure: publicRPC}),
		authconnect.WithAuthorizer(rules()),
		connectmod.WithSlot(connectmod.SlotAuth, denyProcedure{calls: &after}),
	)

	// The authz entry set before the authorizer still runs.
	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	// The token check sits between the two other auth entries: only the first sees a rejected call.
	_, err = call(t, e.base, privateRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	testza.AssertEqual(t, int32(2), before.Load())
	testza.AssertEqual(t, int32(1), after.Load())

	_, err = call(t, e.base, privateRPC, e.scoped(watchScope))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

func TestWithAuthorizer_NilWithRequiredSlotsFailsInit(t *testing.T) {
	t.Parallel()

	err := initError(t,
		authconnect.WithAuthorizer(nil),
		connectmod.WithRequiredSlots(connectmod.SlotAuth, connectmod.SlotAuthz),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth, authz")
}

// A handler mounted by hand: the plain authorization interceptor inside the
// plain authentication one.
func TestAuthzInterceptor_OnAPlainHandler(t *testing.T) {
	t.Parallel()

	jwks, reg := plainRegistry(t)
	table := rules()

	opts := connect.WithInterceptors(
		connectmod.NewErrorBoundary(nil),
		authconnect.Interceptor(reg, authconnect.WithPublic(table.IsPublic)),
		authconnect.AuthzInterceptor(table),
	)
	mux := http.NewServeMux()
	mux.Handle(privateRPC, connect.NewUnaryHandler(privateRPC, whoami, opts))
	mux.Handle(publicRPC, connect.NewUnaryHandler(publicRPC, whoami, opts))
	mux.Handle(streamRPC, connect.NewServerStreamHandler(streamRPC, streamDeadline, opts))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	sign := func(scope string) string { return scoped(jwks, scope) }

	got, err := call(t, srv.URL, publicRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)

	_, err = call(t, srv.URL, privateRPC, sign(watchScope))
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	_, err = call(t, srv.URL, privateRPC, sign(readScope))
	testza.AssertNoError(t, err)

	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(stream(t, srv.URL, sign(readScope))))
	testza.AssertNil(t, stream(t, srv.URL, sign(watchScope)))
}
