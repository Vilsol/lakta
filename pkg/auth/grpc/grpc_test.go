package authgrpc_test

import (
	"context"
	stderrors "errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

const testSecret = "grpc-adapter-dev-secret" //nolint:gosec // test-only fixture secret

const (
	methodGet   = "/pkg.Service/Get"
	methodLogin = "/pkg.Service/Login"
)

func isLogin(procedure string) bool { return procedure == methodLogin }

func TestMain(m *testing.M) {
	_ = os.Setenv("LAKTA_PROFILE", "test")
	os.Exit(m.Run())
}

func testRegistry(t *testing.T) *verifier.Registry {
	t.Helper()
	h := testkit.NewHarness(t)
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.auth.verifier.default.static_key.secret":   testSecret,
		"modules.auth.verifier.default.static_key.profiles": []string{"test"},
		"modules.auth.verifier.default.scope_claim":         "scope",
		"modules.auth.verifier.default.roles_claim":         "roles",
	}, "."), nil))
	mod := verifier.NewModule()
	testza.AssertNoError(t, mod.LoadConfig(k))
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), mod))
	t.Cleanup(func() { _ = mod.Shutdown(h.Ctx()) })
	reg, err := lakta.Invoke[*verifier.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

func bearerCtx(t *testing.T, scopes, roles []string) context.Context {
	t.Helper()
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+signToken(t, scopes, roles)))
}

func signToken(t *testing.T, scopes, roles []string) string {
	t.Helper()
	now := time.Now()
	b := jwt.NewBuilder().Issuer("dev-cli").Subject("user-1").IssuedAt(now).Expiration(now.Add(time.Hour))
	if scopes != nil {
		b = b.Claim("scope", spaceJoin(scopes))
	}
	if roles != nil {
		b = b.Claim("roles", anySlice(roles))
	}
	tok, err := b.Build()
	testza.AssertNoError(t, err)
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.HS256(), []byte(testSecret)))
	testza.AssertNoError(t, err)
	return string(signed)
}

func spaceJoin(in []string) string {
	out := ""
	var outSb72 strings.Builder
	for i, s := range in {
		if i > 0 {
			outSb72.WriteString(" ")
		}
		outSb72.WriteString(s)
	}
	out += outSb72.String()
	return out
}

func anySlice(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func appCode(t *testing.T, err error) codes.Code {
	t.Helper()
	var appErr *errpkg.AppError
	testza.AssertTrue(t, stderrors.As(err, &appErr))
	return appErr.GRPC
}

// build calls New's constructor the way the server module does.
func build(t *testing.T, opts ...authgrpc.Option) authgrpc.Interceptors {
	t.Helper()

	opts = append([]authgrpc.Option{authgrpc.WithRegistry(testRegistry(t))}, opts...)
	values, err := lakta.ConstructorFor[authgrpc.Interceptors]("test", authgrpc.New(opts...)).Call(t.Context())
	testza.AssertNoError(t, err)

	pair, ok := lakta.As[authgrpc.Interceptors](values[0])
	testza.AssertTrue(t, ok)

	return pair
}

// fakeStream is a server stream that only carries a context.
type fakeStream struct {
	grpc.ServerStream

	ctx context.Context //nolint:containedctx // a stream carries its context
}

func (s fakeStream) Context() context.Context { return s.ctx }

func TestUnary_ValidToken_SetsPrincipal(t *testing.T) {
	t.Parallel()
	ic := build(t).Unary

	var gotSubject string
	handler := func(ctx context.Context, _ any) (any, error) {
		p, ok := verifier.PrincipalFrom(ctx)
		testza.AssertTrue(t, ok)
		gotSubject = p.Subject
		return "ok", nil
	}
	_, err := ic(bearerCtx(t, []string{scopeRead}, nil), nil, &grpc.UnaryServerInfo{FullMethod: methodGet}, handler)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "user-1", gotSubject)
}

func TestUnary_NoToken_Unauthenticated(t *testing.T) {
	t.Parallel()
	ic := build(t).Unary

	called := false
	handler := func(context.Context, any) (any, error) { called = true; return nil, nil }
	_, err := ic(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: methodGet}, handler)
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))
	testza.AssertFalse(t, called)
}

func TestStream_ValidToken_SetsPrincipal(t *testing.T) {
	t.Parallel()
	ic := build(t).Stream

	var gotSubject string
	handler := func(_ any, ss grpc.ServerStream) error {
		p, ok := verifier.PrincipalFrom(ss.Context())
		testza.AssertTrue(t, ok)
		gotSubject = p.Subject
		return nil
	}
	err := ic(nil, fakeStream{ctx: bearerCtx(t, nil, nil)}, &grpc.StreamServerInfo{FullMethod: methodGet}, handler)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "user-1", gotSubject)
}

func TestStream_NoToken_Unauthenticated(t *testing.T) {
	t.Parallel()
	ic := build(t).Stream

	called := false
	handler := func(any, grpc.ServerStream) error { called = true; return nil }
	err := ic(nil, fakeStream{ctx: context.Background()}, &grpc.StreamServerInfo{FullMethod: methodGet}, handler)
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))
	testza.AssertFalse(t, called)
}

func TestWithPublic_MissingTokenPassesOnlyThere(t *testing.T) {
	t.Parallel()
	pair := build(t, authgrpc.WithPublic(isLogin))

	anonymous := false
	handler := func(ctx context.Context, _ any) (any, error) {
		_, authenticated := verifier.PrincipalFrom(ctx)
		anonymous = !authenticated
		return "ok", nil
	}

	_, err := pair.Unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: methodLogin}, handler)
	testza.AssertNoError(t, err)
	testza.AssertTrue(t, anonymous)

	_, err = pair.Unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: methodGet}, handler)
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))

	streamHandler := func(any, grpc.ServerStream) error { return nil }
	testza.AssertNoError(t, pair.Stream(nil, fakeStream{ctx: context.Background()}, &grpc.StreamServerInfo{FullMethod: methodLogin}, streamHandler))
	err = pair.Stream(nil, fakeStream{ctx: context.Background()}, &grpc.StreamServerInfo{FullMethod: methodGet}, streamHandler)
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))
}

func TestWithPublic_TokenIsStillVerified(t *testing.T) {
	t.Parallel()
	ic := build(t, authgrpc.WithPublic(isLogin)).Unary

	authenticated := false
	handler := func(ctx context.Context, _ any) (any, error) {
		_, authenticated = verifier.PrincipalFrom(ctx)
		return "ok", nil
	}

	_, err := ic(bearerCtx(t, nil, nil), nil, &grpc.UnaryServerInfo{FullMethod: methodLogin}, handler)
	testza.AssertNoError(t, err)
	testza.AssertTrue(t, authenticated)

	forged := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer not-a-jwt"))
	_, err = ic(forged, nil, &grpc.UnaryServerInfo{FullMethod: methodLogin}, handler)
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))
}

func TestNew_DependsOnTheRegistryUnlessGiven(t *testing.T) {
	t.Parallel()

	fromDI := lakta.ConstructorFor[authgrpc.Interceptors]("test", authgrpc.New())
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*verifier.Registry]()}, fromDI.Dependencies())

	given := lakta.ConstructorFor[authgrpc.Interceptors]("test", authgrpc.New(authgrpc.WithRegistry(testRegistry(t))))
	testza.AssertLen(t, given.Dependencies(), 0)

	_, err := lakta.ConstructorFor[authgrpc.Interceptors]("test", authgrpc.New(authgrpc.WithRegistry(nil))).Call(t.Context())
	testza.AssertNotNil(t, err)
}

func TestRequireScope_PermissionDenied(t *testing.T) {
	t.Parallel()
	ctx := verifier.ContextWithPrincipal(context.Background(), &verifier.Principal{Scopes: []string{scopeRead}})
	err := authgrpc.RequireScope(ctx, "admin")
	testza.AssertEqual(t, codes.PermissionDenied, appCode(t, err))

	testza.AssertNoError(t, authgrpc.RequireScope(ctx, scopeRead))
}

func TestRequireRole_PermissionDenied(t *testing.T) {
	t.Parallel()
	ctx := verifier.ContextWithPrincipal(context.Background(), &verifier.Principal{Roles: []string{"viewer"}})
	err := authgrpc.RequireRole(ctx, "editor")
	testza.AssertEqual(t, codes.PermissionDenied, appCode(t, err))
	testza.AssertNoError(t, authgrpc.RequireRole(ctx, "viewer"))
}

func TestRequireScope_NoPrincipal_Unauthenticated(t *testing.T) {
	t.Parallel()
	err := authgrpc.RequireScope(context.Background(), "admin")
	testza.AssertEqual(t, codes.Unauthenticated, appCode(t, err))
}
