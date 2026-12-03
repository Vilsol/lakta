package authfiber_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"github.com/hellofresh/health-go/v5"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

const (
	healthPath  = "/healthz"
	orderPath   = "/orders/42"
	statusPath  = "/status"
	reportsPath = "/admin/reports"
	staffPath   = "/admin/staff/7"

	orderProcedure  = "GET /orders/:id"
	statusProcedure = "GET /status"
	adminProcedures = "GET /admin/*"

	scopeOrders = "orders:read"
	roleAdmin   = "admin"
	denied      = "permission denied"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // test sink
}

// failures returns the "http request failed" lines written so far.
func (b *syncBuffer) failures() []string {
	b.mu.Lock()
	defer b.mu.Unlock()

	var lines []string
	for line := range strings.Lines(b.buf.String()) {
		if strings.Contains(line, "http request failed") {
			lines = append(lines, line)
		}
	}

	return lines
}

func (b *syncBuffer) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func orderRules() authz.Rules {
	return authz.Rules{
		statusProcedure: authz.Public(),
		orderProcedure:  authz.AnyScope(scopeOrders),
		adminProcedures: authz.Role(roleAdmin),
	}
}

func orderRoutes(app *fiber.App) {
	app.Get(statusPath, whoami)
	app.Get("/orders/:id", whoami)
	admin := app.Group("/admin")
	admin.Get("/reports", whoami)
	admin.Get("/audit/:id", whoami)
}

// start boots a fiber module with the options next to a verifier, a health
// registry and the extra modules. The returned buffer receives the log; the
// slice's Shutdown returns the boot error when Init failed.
func start(t *testing.T, extra []lakta.Module, options ...fiberserver.Option) (*fiberserver.Module, *syncBuffer, *testkit.Slice) {
	t.Helper()

	listen := func(c *fiberserver.Config) {
		c.Host = "127.0.0.1"
		c.Port = 0
		c.HealthPath = healthPath
	}
	server := fiberserver.NewModule(append([]fiberserver.Option{listen}, options...)...)

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(verifierConfig(), "."), nil))

	registry, err := health.New()
	testza.AssertNoError(t, err)

	logs := &syncBuffer{}
	slice := testkit.NewSlice(t, server, verifier.NewModule()).With(extra...).WithConfig(k.Raw())
	testkit.Mock(slice, registry)
	testkit.Mock(slice, slog.New(slog.NewJSONHandler(logs, nil)))

	return server, logs, slice.Start()
}

func serve(t *testing.T, options ...fiberserver.Option) (*fiberserver.Module, *syncBuffer) {
	t.Helper()

	server, logs, _ := start(t, nil, options...)

	return server, logs
}

func request(t *testing.T, server *fiberserver.Module, method, path, bearer string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+testkit.WaitForAddr(t, server).String()+path, nil)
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

func TestWithAuthorizer_Rules(t *testing.T) {
	t.Parallel()

	server, logs := serve(t, authfiber.WithAuthorizer(orderRules()), fiberserver.WithRouter(orderRoutes))

	reader, stranger, admin := token(t, []string{scopeOrders}, nil), token(t, []string{scopeRead}, nil), token(t, nil, []string{roleAdmin})

	for _, tt := range []struct {
		name         string
		method, path string
		bearer       string
		status       int
	}{
		{"public without a token", http.MethodGet, statusPath, "", fiber.StatusOK},
		{"allowed by the rule of the route pattern", http.MethodGet, orderPath, reader, fiber.StatusOK},
		{"refused", http.MethodGet, orderPath, stranger, fiber.StatusForbidden},
		{"no token", http.MethodGet, orderPath, "", fiber.StatusUnauthorized},
		{"a trailing slash reaches the same route", http.MethodGet, orderPath + "/", stranger, fiber.StatusForbidden},
		{"so does another case", http.MethodGet, "/ORDERS/42", stranger, fiber.StatusForbidden},
		{"prefix rule allows", http.MethodGet, reportsPath, admin, fiber.StatusOK},
		{"prefix rule covers a deeper route", http.MethodGet, "/admin/audit/7", admin, fiber.StatusOK},
		{"prefix rule refuses", http.MethodGet, reportsPath, reader, fiber.StatusForbidden},
		{"HEAD is allowed by the GET rule", http.MethodHead, orderPath, reader, fiber.StatusOK},
		{"HEAD is refused by the GET rule", http.MethodHead, orderPath, stranger, fiber.StatusForbidden},
		{"HEAD of a public GET needs no token", http.MethodHead, statusPath, "", fiber.StatusOK},
		{"no route", http.MethodGet, "/nowhere", reader, fiber.StatusNotFound},
		{"no route and no token", http.MethodGet, "/nowhere", "", fiber.StatusUnauthorized},
		{"health needs no rule", http.MethodGet, healthPath, "", fiber.StatusOK},
		{"health by HEAD", http.MethodHead, healthPath, "", fiber.StatusOK},
	} {
		status, _ := request(t, server, tt.method, tt.path, tt.bearer)
		testza.AssertEqual(t, tt.status, status, tt.name)
	}

	// The caller is told nothing; the log has the reason and the procedure.
	logs.reset()
	status, body := request(t, server, http.MethodGet, orderPath, stranger)
	testza.AssertEqual(t, fiber.StatusForbidden, status)
	testza.AssertContains(t, body, "PERMISSION_DENIED")
	testza.AssertContains(t, body, denied)
	testza.AssertNotContains(t, body, scopeOrders)

	failures := logs.failures()
	testza.AssertLen(t, failures, 1)
	testza.AssertContains(t, failures[0], "caller holds none of the scopes [orders:read]")
	testza.AssertContains(t, failures[0], orderProcedure)
}

// A handler mounted with app.Use is not a route: it has no procedure, so no
// rule could cover it, and it must not be reachable behind an authorizer.
func TestWithAuthorizer_NothingRunsWithoutAProcedure(t *testing.T) {
	t.Parallel()

	reached := false
	server, _ := serve(t, authfiber.WithAuthorizer(orderRules()), fiberserver.WithRouter(func(app *fiber.App) {
		orderRoutes(app)
		app.Use("/files", func(c fiber.Ctx) error {
			reached = true
			return c.SendString("file")
		})
	}))

	status, body := request(t, server, http.MethodGet, "/files/secret.txt", token(t, nil, []string{roleAdmin}))
	testza.AssertEqual(t, fiber.StatusNotFound, status)
	testza.AssertNotContains(t, body, "file")
	testza.AssertFalse(t, reached)
}

func TestWithAuthorizer_RouteWithoutRuleFailsInit(t *testing.T) {
	t.Parallel()

	rules := orderRules()
	delete(rules, orderProcedure)

	_, _, slice := start(t, nil, authfiber.WithAuthorizer(rules), fiberserver.WithRouter(orderRoutes), fiberserver.WithRouter(func(app *fiber.App) {
		app.Post("/orders", whoami)
	}))

	err := slice.Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no authorization rule for: GET /orders/:id, POST /orders ")
	testza.AssertNotContains(t, err.Error(), healthPath)
}

// policy is a dependency the authorizer's constructor takes from DI.
type policy struct{ rules authz.Rules }

func TestWithAuthorizer_ConstructorIsResolvedFromDIAndBuiltOnce(t *testing.T) {
	t.Parallel()

	var built atomic.Int32
	newAuthorizer := func(p *policy) (authz.Authorizer, error) {
		built.Add(1)
		return p.rules, nil
	}

	options := []fiberserver.Option{authfiber.WithAuthorizer(newAuthorizer), fiberserver.WithRouter(orderRoutes)}

	// The constructor's parameter is a dependency of the fiber module.
	err := lakta.NewRuntime(fiberserver.NewModule(options...), verifier.NewModule()).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "authfiber_test.policy")

	provide := func(rules authz.Rules) []lakta.Module {
		return []lakta.Module{lakta.Provide(func() *policy { return &policy{rules: rules} })}
	}

	server, _, _ := start(t, provide(orderRules()), options...)

	// The public check, the authz slot and the coverage check use that one instance.
	status, _ := request(t, server, http.MethodGet, statusPath, "")
	testza.AssertEqual(t, fiber.StatusOK, status)
	status, _ = request(t, server, http.MethodGet, orderPath, token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
	testza.AssertEqual(t, int32(1), built.Load())

	_, _, slice := start(t, provide(authz.Rules{adminProcedures: authz.Role(roleAdmin)}), options...)
	err = slice.Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no authorization rule for: GET /orders/:id, GET /status ")
}

// onlyAuthorize is an authorizer that is not a rule table: it has no Covers
// and no IsPublic.
type onlyAuthorize struct {
	mu   sync.Mutex
	seen []string
}

func (a *onlyAuthorize) Authorize(ctx context.Context, procedure string) error {
	a.mu.Lock()
	a.seen = append(a.seen, procedure)
	a.mu.Unlock()

	if p, ok := verifier.PrincipalFrom(ctx); !ok || !p.HasScope(scopeOrders) {
		return apperrors.PermissionDenied(denied)
	}

	return nil
}

func TestWithAuthorizer_CustomAuthorizer(t *testing.T) {
	t.Parallel()

	custom := &onlyAuthorize{}
	server, _ := serve(t, authfiber.WithAuthorizer(custom), fiberserver.WithRouter(orderRoutes))

	status, _ := request(t, server, http.MethodGet, orderPath, token(t, []string{scopeOrders}, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	status, _ = request(t, server, http.MethodGet, reportsPath, token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
	// Nothing is public without IsPublic.
	status, _ = request(t, server, http.MethodGet, statusPath, "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)

	custom.mu.Lock()
	defer custom.mu.Unlock()
	testza.AssertEqual(t, []string{orderProcedure, "GET /admin/reports"}, custom.seen)
}

func TestWithAuthorizer_AppendsToWhatTheSlotsHold(t *testing.T) {
	t.Parallel()

	var auth, authorization atomic.Int32
	count := func(n *atomic.Int32) fiber.Handler {
		return func(c fiber.Ctx) error {
			n.Add(1)
			return c.Next()
		}
	}

	server, _ := serve(t,
		fiberserver.WithSlot(fiberserver.SlotAuth, count(&auth)),
		fiberserver.WithSlot(fiberserver.SlotAuthz, count(&authorization)),
		authfiber.WithAuthorizer(orderRules()),
		fiberserver.WithRouter(orderRoutes),
	)

	// Each earlier entry runs before the one WithAuthorizer added refuses.
	status, _ := request(t, server, http.MethodGet, orderPath, "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
	testza.AssertEqual(t, []int32{1, 0}, []int32{auth.Load(), authorization.Load()})

	status, _ = request(t, server, http.MethodGet, orderPath, token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
	testza.AssertEqual(t, []int32{2, 1}, []int32{auth.Load(), authorization.Load()})
}

func TestWithAuthorizer_OptionsOverrideThePublicProcedures(t *testing.T) {
	t.Parallel()

	server, _ := serve(t,
		authfiber.WithAuthorizer(orderRules(), authfiber.WithPublic(func(string) bool { return false })),
		fiberserver.WithRouter(orderRoutes),
	)

	status, _ := request(t, server, http.MethodGet, statusPath, "")
	testza.AssertEqual(t, fiber.StatusUnauthorized, status)
}

func TestWithAuthorizer_NilAddsNothing(t *testing.T) {
	t.Parallel()

	var none authz.Rules
	for _, v := range []any{nil, none} {
		server := fiberserver.NewModule(authfiber.WithAuthorizer(v), fiberserver.WithRequiredSlots(fiberserver.SlotAuthz))

		err := testkit.NewSlice(t, server).Start().Shutdown()
		testza.AssertNotNil(t, err)
		testza.AssertContains(t, err.Error(), "required pipeline slots are empty: authz")
	}
}

// One group of a hand-built app is authorized by a rule table.
func TestAuthzMiddleware_OnOneRouteGroup(t *testing.T) {
	t.Parallel()

	rules := authz.Rules{
		"GET /admin/ping":      authz.Public(),
		"GET /admin/staff/:id": authz.Role(roleAdmin),
	}

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Get("/open", whoami)

	admin := app.Group("/admin",
		authfiber.Middleware(testRegistry(t), authfiber.WithPublic(rules.IsPublic)),
		authfiber.AuthzMiddleware(rules),
	)
	admin.Get("/ping", whoami)
	admin.Get("/staff/:id", whoami)
	admin.Get("/unruled", whoami)

	for _, tt := range []struct {
		path   string
		bearer string
		status int
	}{
		{"/open", "", fiber.StatusOK},
		{"/admin/ping", "", fiber.StatusOK},
		{staffPath, "", fiber.StatusUnauthorized},
		{staffPath, token(t, nil, []string{roleAdmin}), fiber.StatusOK},
		{staffPath, token(t, nil, []string{"viewer"}), fiber.StatusForbidden},
		// The table refuses what it has no rule for.
		{"/admin/unruled", token(t, nil, []string{roleAdmin}), fiber.StatusForbidden},
		{"/admin/nowhere", token(t, nil, []string{roleAdmin}), fiber.StatusNotFound},
	} {
		status, _ := do(t, app, tt.path, tt.bearer)
		testza.AssertEqual(t, tt.status, status, tt.path)
	}
}
