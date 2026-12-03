package authfiber_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwt"
	"github.com/valyala/fasthttp"
)

const (
	benchRules       = 50
	benchPrefixRules = 5
	benchClientIP    = "203.0.113.7"
)

// benchTable is a table of benchRules rules: exact keys for the filler routes,
// orderProcedure and statusProcedure, and benchPrefixRules prefix keys, one of
// which (adminProcedures) is the only rule covering the admin routes.
func benchTable() authz.Rules {
	rules := authz.Rules{
		statusProcedure: authz.Public(),
		orderProcedure:  authz.AnyScope(scopeOrders),
		adminProcedures: authz.Role(roleAdmin),
	}
	for i := range benchPrefixRules - 1 {
		rules["GET /internal/area"+strconv.Itoa(i)+"/*"] = authz.Role(roleAdmin)
	}
	for i := 0; len(rules) < benchRules; i++ {
		rules[benchFillerProcedure(i)] = authz.AnyScope(scopeOrders)
	}

	return rules
}

func benchFillerProcedure(i int) string {
	return "GET /api/v1/resource" + strconv.Itoa(i) + "/:id"
}

// benchRoutes registers a route for every exact filler rule and then the two
// the benchmarks request, so naming their procedure scans the whole table.
func benchRoutes(app *fiber.App) {
	for i := range benchRules - benchPrefixRules - 2 {
		app.Get("/api/v1/resource"+strconv.Itoa(i)+"/:id", whoami)
	}
	orderRoutes(app)
}

func benchPrincipal() *verifier.Principal {
	return &verifier.Principal{Subject: subject, Scopes: []string{scopeRead, scopeOrders}, Roles: []string{roleAdmin}}
}

// asPrincipal stands in for the auth slot's token verification.
func asPrincipal(p *verifier.Principal) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.SetContext(verifier.ContextWithPrincipal(c.Context(), p))
		return c.Next()
	}
}

func benchRegistry(tb testing.TB) *verifier.Registry {
	tb.Helper()

	// The verifier warns about the static key at Init, into the benchmark's output.
	ctx := slox.Into(lakta.NewContext(context.Background()), slog.New(slog.DiscardHandler))

	k := koanf.New(".")
	testza.AssertNoError(tb, k.Load(confmap.Provider(verifierConfig(), "."), nil))

	m := verifier.NewModule()
	testza.AssertNoError(tb, m.LoadConfig(k))
	testza.AssertNoError(tb, lakta.InitModule(ctx, m))
	tb.Cleanup(func() { _ = m.Shutdown(ctx) })

	reg, err := lakta.Invoke[*verifier.Registry](ctx)
	testza.AssertNoError(tb, err)

	return reg
}

func benchToken(tb testing.TB) string {
	tb.Helper()

	now := time.Now()
	tok, err := jwt.NewBuilder().Issuer("dev-cli").Subject(subject).IssuedAt(now).Expiration(now.Add(time.Hour)).
		Claim("scope", scopeOrders).Claim("roles", []any{roleAdmin}).Build()
	testza.AssertNoError(tb, err)

	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.HS256(), []byte(testSecret)))
	testza.AssertNoError(tb, err)

	return string(signed)
}

// benchHandler initializes a fiber module with the options and returns its
// app's handler, so requests are served without a socket. Telemetry is left
// out: it costs several times what is measured here and would bury it.
func benchHandler(tb testing.TB, options ...fiberserver.Option) fasthttp.RequestHandler {
	tb.Helper()

	var app *fiber.App

	// A real handler: slog.DiscardHandler would skip the formatting being measured.
	formatting := slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // see above
	ctx := slox.Into(lakta.NewContext(context.Background()), formatting)
	m := fiberserver.NewModule(append([]fiberserver.Option{
		fiberserver.ReplaceSlot(fiberserver.SlotTelemetry),
		fiberserver.WithRouter(benchRoutes),
		fiberserver.WithRouter(func(built *fiber.App) { app = built }),
	}, options...)...)

	// The runtime hands a sync module its context before Start; nothing else may.
	field := reflect.ValueOf(&m.SyncCtx).Elem().FieldByName("ctx")
	reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem().Set(reflect.ValueOf(ctx))

	testza.AssertNoError(tb, lakta.InitModule(ctx, m))

	return app.Handler()
}

// benchRequest returns a function that serves one GET of path through
// handler, checked once to be answered 200.
func benchRequest(tb testing.TB, handler fasthttp.RequestHandler, path, bearer string) func() {
	tb.Helper()

	var req fasthttp.Request
	req.Header.SetMethod(fiber.MethodGet)
	req.Header.SetHost("bench.local")
	req.SetRequestURI(path)
	if bearer != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+bearer)
	}

	fctx := &fasthttp.RequestCtx{}
	fctx.Init(&req, &net.TCPAddr{IP: net.ParseIP(benchClientIP)}, nil)

	// fasthttp does this between two requests on a connection: fiber keeps the
	// request context and c.Locals in the user values.
	serve := func() {
		fctx.Response.Reset()
		fctx.ResetUserValues()
		handler(fctx)
	}

	serve()
	testza.AssertEqual(tb, fiber.StatusOK, fctx.Response.StatusCode())

	return serve
}

func benchServe(b *testing.B, handler fasthttp.RequestHandler, path, bearer string) {
	b.Helper()

	serve := benchRequest(b, handler, path, bearer)

	b.ReportAllocs()
	for b.Loop() {
		serve()
	}
}

// asCaller puts the caller in the context where the auth slot would.
func asCaller() fiberserver.Option {
	return fiberserver.WithSlot(fiberserver.SlotAuth, asPrincipal(benchPrincipal()))
}

// withRules is the module behind the table. WithOptional lets a request
// without a token through to the stand-in for the caller.
func withRules(tb testing.TB) fasthttp.RequestHandler {
	tb.Helper()

	return benchHandler(tb, authfiber.WithAuthorizer(benchTable(), authfiber.WithRegistry(benchRegistry(tb)), authfiber.WithOptional()), asCaller())
}

// BenchmarkAuthorizer serves a request through the module's defaults and a
// table of 50 rules, with the caller already in the context so that only
// authorization is measured: no authorizer, a rule found by its exact key,
// and one found by a "/*" prefix. "verified" is the same request with its
// token verified by the auth slot instead.
func BenchmarkAuthorizer(b *testing.B) {
	b.Run("no-authorizer", func(b *testing.B) {
		benchServe(b, benchHandler(b, asCaller()), orderPath, "")
	})

	b.Run("rules/exact", func(b *testing.B) {
		benchServe(b, withRules(b), orderPath, "")
	})

	b.Run("rules/prefix", func(b *testing.B) {
		benchServe(b, withRules(b), reportsPath, "")
	})

	b.Run("rules/exact/verified", func(b *testing.B) {
		handler := benchHandler(b, authfiber.WithAuthorizer(benchTable(), authfiber.WithRegistry(benchRegistry(b))))
		benchServe(b, handler, orderPath, benchToken(b))
	})
}

// BenchmarkRulesAuthorize is the table lookup alone.
func BenchmarkRulesAuthorize(b *testing.B) {
	rules := benchTable()
	ctx := verifier.ContextWithPrincipal(context.Background(), benchPrincipal())

	for _, c := range []struct{ name, procedure string }{
		{"exact", orderProcedure},
		{"prefix", "GET /admin/reports"},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := rules.Authorize(ctx, c.procedure); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkVerify is what the auth slot spends on a static-key HS256 token.
func BenchmarkVerify(b *testing.B) {
	reg, token := benchRegistry(b), benchToken(b)
	ctx := context.Background()

	b.ReportAllocs()
	for b.Loop() {
		if _, err := reg.Verify(ctx, token); err != nil {
			b.Fatal(err)
		}
	}
}
