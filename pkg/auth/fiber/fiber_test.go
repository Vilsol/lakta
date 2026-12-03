package authfiber_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

const testSecret = "fiber-adapter-dev-secret" //nolint:gosec // test-only fixture secret

const (
	scopeRead = "read"
	subject   = "user-1"
	anonymous = "anonymous"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("LAKTA_PROFILE", "test")
	os.Exit(m.Run())
}

func verifierConfig() map[string]any {
	return map[string]any{
		"modules.auth.verifier.default.static_key.secret":   testSecret,
		"modules.auth.verifier.default.static_key.profiles": []string{"test"},
		"modules.auth.verifier.default.scope_claim":         "scope",
		"modules.auth.verifier.default.roles_claim":         "roles",
	}
}

func testRegistry(t *testing.T) *verifier.Registry {
	t.Helper()
	h := testkit.NewHarness(t)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(verifierConfig(), "."), nil))

	m := verifier.NewModule()
	testza.AssertNoError(t, m.LoadConfig(k))
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(h.Ctx()) })

	reg, err := lakta.Invoke[*verifier.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

func token(t *testing.T, scopes, roles []string) string {
	t.Helper()
	now := time.Now()
	b := jwt.NewBuilder().Issuer("dev-cli").Subject(subject).
		IssuedAt(now).Expiration(now.Add(time.Hour))
	if scopes != nil {
		b = b.Claim("scope", joinSpace(scopes))
	}
	if roles != nil {
		b = b.Claim("roles", toAny(roles))
	}
	tok, err := b.Build()
	testza.AssertNoError(t, err)
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.HS256(), []byte(testSecret)))
	testza.AssertNoError(t, err)
	return string(signed)
}

func joinSpace(in []string) string {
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

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// build resolves what New returns the way the fiber module's slot does.
func build(t *testing.T, opts ...authfiber.Option) fiber.Handler {
	t.Helper()
	values, err := lakta.ConstructorFor[fiber.Handler]("test", authfiber.New(opts...)).Call(t.Context())
	testza.AssertNoError(t, err)
	handler, ok := lakta.As[fiber.Handler](values[0])
	testza.AssertTrue(t, ok)
	return handler
}

func whoami(c fiber.Ctx) error {
	if p, ok := verifier.PrincipalFrom(c.Context()); ok {
		return c.SendString(p.Subject) //nolint:wrapcheck // test handler
	}
	return c.SendString(anonymous) //nolint:wrapcheck // test handler
}

func newApp(t *testing.T, reg *verifier.Registry) *fiber.App {
	t.Helper()
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	guard := build(t, authfiber.WithRegistry(reg))

	app.Get("/me", guard, func(c fiber.Ctx) error {
		p, ok := verifier.PrincipalFrom(c.Context())
		testza.AssertTrue(t, ok)
		return c.SendString(p.Subject)
	})
	app.Get("/admin", guard, authfiber.RequireScope("admin"), func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	app.Get("/role", guard, authfiber.RequireRole("editor"), func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	return app
}

func do(t *testing.T, app *fiber.App, path, bearer string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := app.Test(req)
	testza.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	return resp.StatusCode, string(body)
}

// One group of a hand-built app is authenticated, the rest is open.
func TestMiddleware_OnOneRouteGroup(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Get("/open", whoami)

	admin := app.Group("/admin", authfiber.Middleware(testRegistry(t),
		authfiber.WithPublic(func(procedure string) bool { return procedure == "GET /admin/ping" }),
	))
	admin.Get("/me", whoami)
	admin.Get("/ping", whoami)
	admin.Get("/users", authfiber.RequireScope("admin"), whoami)

	const me, rejected = "/admin/me", "authentication required"

	tests := []struct {
		path   string
		bearer string
		status int
		body   string
	}{
		{"/open", "", fiber.StatusOK, anonymous},
		{me, "", fiber.StatusUnauthorized, rejected},
		{me, "garbage.token.here", fiber.StatusUnauthorized, rejected},
		{me, token(t, []string{scopeRead}, nil), fiber.StatusOK, subject},
		{"/admin/ping", "", fiber.StatusOK, anonymous},
		{"/admin/users", token(t, []string{scopeRead}, nil), fiber.StatusForbidden, "permission denied"},
		{"/admin/users", token(t, []string{"admin"}, nil), fiber.StatusOK, subject},
	}

	for _, tt := range tests {
		status, body := do(t, app, tt.path, tt.bearer)
		testza.AssertEqual(t, tt.status, status, tt.path)
		testza.AssertContains(t, body, tt.body, tt.path)
	}
}

func TestNew_SetsPrincipal(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	status, body := do(t, app, "/me", token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, subject, body)
}

func TestNew_NoToken_401(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	status, body := do(t, app, "/me", "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
	testza.AssertContains(t, body, "authentication required")
}

func TestNew_BadToken_401(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	status, _ := do(t, app, "/me", "garbage.token.here")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
}

func TestRequireScope_403_WhenPrincipalLacksScope(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	status, body := do(t, app, "/admin", token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
	testza.AssertContains(t, body, "permission denied")
}

func TestRequireScope_200_WhenPrincipalHasScope(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	status, _ := do(t, app, "/admin", token(t, []string{"admin"}, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
}

func TestRequireScope_401_WhenNoPrincipal(t *testing.T) {
	t.Parallel()
	reg := testRegistry(t)
	// /admin without New in front: RequireScope alone must 401 (no principal).
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Get("/bare", authfiber.RequireScope("admin"), func(c fiber.Ctx) error { return c.SendString("ok") })
	_ = reg
	status, _ := do(t, app, "/bare", "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
}

func TestRequireRole_403_vs_200(t *testing.T) {
	t.Parallel()
	app := newApp(t, testRegistry(t))
	s1, _ := do(t, app, "/role", token(t, nil, []string{"viewer"}))
	testza.AssertEqual(t, fiber.StatusForbidden, s1)
	s2, _ := do(t, app, "/role", token(t, nil, []string{"editor"}))
	testza.AssertEqual(t, fiber.StatusOK, s2)
}

func TestWithOptional_AllowsAnonymous(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(build(t, authfiber.WithRegistry(testRegistry(t)), authfiber.WithOptional()))
	app.Get("/opt", whoami)

	s1, b1 := do(t, app, "/opt", "")
	testza.AssertEqual(t, fiber.StatusOK, s1)
	testza.AssertEqual(t, anonymous, b1)
	s2, b2 := do(t, app, "/opt", token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusOK, s2)
	testza.AssertEqual(t, subject, b2)
	s3, b3 := do(t, app, "/opt", "garbage.token.here")
	testza.AssertEqual(t, fiber.StatusOK, s3)
	testza.AssertEqual(t, anonymous, b3)
}

func TestWithPublic_MatchesTheRouteTheRequestReaches(t *testing.T) {
	t.Parallel()

	var asked []string
	public := func(procedure string) bool {
		asked = append(asked, procedure)
		return procedure == "GET /api/users/:id" || procedure == "GET /api/open"
	}

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(build(t, authfiber.WithRegistry(testRegistry(t)), authfiber.WithPublic(public)))
	api := app.Group("/api")
	// Registered first, so it is the route a request for /api/users/me reaches.
	api.Get("/users/me", whoami)
	api.Get("/users/:id", whoami)
	api.Get("/open", whoami)
	api.Post("/open", whoami)

	for path, want := range map[string]int{
		"/api/users/42":  fiber.StatusOK,
		"/api/users/me":  fiber.StatusUnauthorized,
		"/api/open":      fiber.StatusOK,
		"/api/nowhere":   fiber.StatusUnauthorized,
		"/api/users/1/x": fiber.StatusUnauthorized,
	} {
		status, _ := do(t, app, path, "")
		testza.AssertEqual(t, want, status, path)
	}

	// Asked once per route, not per request.
	testza.AssertEqual(t, []string{"GET /api/users/me", "GET /api/users/:id", "GET /api/open", "POST /api/open"}, withMethods(asked, "GET", "POST"))

	// A token still authenticates on a public route, and a bad one is refused.
	status, body := do(t, app, "/api/open", token(t, nil, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, subject, body)
	status, _ = do(t, app, "/api/open", "garbage.token.here")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)

	// Routes added later are picked up.
	app.Get("/late", whoami)
	status, _ = do(t, app, "/late", "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
	testza.AssertContains(t, asked, "GET /late")
}

func withMethods(procedures []string, methods ...string) []string {
	var out []string
	for _, procedure := range procedures {
		method, _, _ := strings.Cut(procedure, " ")
		if slices.Contains(methods, method) {
			out = append(out, procedure)
		}
	}
	return out
}

// The verifier module is listed after the fiber module: the slot constructor's
// *verifier.Registry parameter orders them.
func TestNew_ThroughTheAuthSlot(t *testing.T) {
	t.Parallel()

	server := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New(authfiber.WithPublic(func(procedure string) bool {
			return procedure == "GET /open"
		}))),
		fiberserver.WithRouter(func(app *fiber.App) {
			app.Get("/open", whoami)
			app.Get("/me", whoami)
			app.Get("/admin", authfiber.RequireScope("admin"), whoami)
		}),
	)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(verifierConfig(), "."), nil))
	testkit.NewSlice(t, server, verifier.NewModule()).WithConfig(k.Raw()).Start()

	get := func(path, bearer string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+testkit.WaitForAddr(t, server).String()+path, nil)
		testza.AssertNoError(t, err)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		testza.AssertNoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		testza.AssertNoError(t, err)
		return resp.StatusCode, string(body)
	}

	status, body := get("/open", "")
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, anonymous, body)

	status, body = get("/me", "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
	testza.AssertContains(t, body, "authentication required")

	status, body = get("/me", token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, subject, body)

	status, _ = get("/admin", token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
}

func TestNew_WithoutVerifierFailsValidate(t *testing.T) {
	t.Parallel()

	server := fiberserver.NewModule(fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New()))

	err := lakta.NewRuntime(server).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "verifier.Registry")
}
