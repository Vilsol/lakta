package resfiber_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	resfiber "github.com/Vilsol/lakta/pkg/resilience/fiber"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/gofiber/fiber/v3"
)

// handlerTime is how long the module's route takes: longer than the timeout
// policy below allows.
const handlerTime = 20 * time.Millisecond

func newRegistry(t *testing.T, options ...policy.Option) *policy.Registry {
	t.Helper()
	h := testkit.NewHarness(t)
	m := policy.NewModule(options...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

	reg, err := lakta.Invoke[*policy.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

// newApp is a fiber.App built by hand, outside any lakta module: the plain
// middleware on every route, and errfiber rendering what it returns.
//
//nolint:unparam // policyName is a helper knob even though current callers all pass "api"
func newApp(t *testing.T, reg *policy.Registry, policyName string) *fiber.App {
	t.Helper()
	middleware, err := resfiber.Middleware(reg, policyName)
	testza.AssertNoError(t, err)

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(middleware)
	app.Get("/", func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	return app
}

func problemCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()

	var body struct {
		Code string `json:"code"`
	}
	testza.AssertNoError(t, json.NewDecoder(resp.Body).Decode(&body))

	return body.Code
}

func TestNew_PassesThroughWithinLimits(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t, policy.WithPolicy("api",
		ratelimiter.NewBursty[any](10, time.Minute),
	))
	app := newApp(t, reg, "api")

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, fiber.StatusOK, resp.StatusCode)
}

func TestNew_RateLimitMapsTo429(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t, policy.WithPolicy("api",
		ratelimiter.NewBursty[any](1, time.Minute),
	))
	app := newApp(t, reg, "api")

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, fiber.StatusOK, resp.StatusCode)

	resp, err = app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, fiber.StatusTooManyRequests, resp.StatusCode)
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), problemCode(t, resp))
}

// One group of a hand-built app is limited, the rest is not.
func TestMiddleware_OnOneRouteGroup(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t, policy.WithPolicy("exports", ratelimiter.NewBursty[any](1, time.Minute)))
	exports, err := resfiber.Middleware(reg, "exports")
	testza.AssertNoError(t, err)

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	ok := func(c fiber.Ctx) error { return c.SendString("ok") }
	app.Group("/exports", exports).Get("/:id", ok)
	app.Get("/notes", ok)

	status := func(path string) int {
		resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		testza.AssertNoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}

	testza.AssertEqual(t, fiber.StatusOK, status("/exports/1"))
	testza.AssertEqual(t, fiber.StatusTooManyRequests, status("/exports/2"))
	testza.AssertEqual(t, fiber.StatusOK, status("/notes"))
	testza.AssertEqual(t, fiber.StatusOK, status("/notes"))
}

func TestNew_OpenBreakerMapsTo503(t *testing.T) {
	t.Parallel()
	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()
	reg := newRegistry(t, policy.WithPolicy("api", breaker))
	app := newApp(t, reg, "api")

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, fiber.StatusServiceUnavailable, resp.StatusCode)
	testza.AssertEqual(t, string(apperrors.CodeUnavailable), problemCode(t, resp))
}

func TestNew_HandlerErrorPassesThrough(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t, policy.WithPolicy("api", ratelimiter.NewBursty[any](10, time.Minute)))
	middleware, err := resfiber.Middleware(reg, "api")
	testza.AssertNoError(t, err)

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Get("/", middleware, func(fiber.Ctx) error { return apperrors.NotFound("no such note") })

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, fiber.StatusNotFound, resp.StatusCode)
	testza.AssertEqual(t, string(apperrors.CodeNotFound), problemCode(t, resp))
}

func TestMiddleware_UnknownPolicyErrors(t *testing.T) {
	t.Parallel()
	reg := newRegistry(t)

	_, err := resfiber.Middleware(reg, "missing")
	testza.AssertNotNil(t, err)
}

func newServer(options ...fiberserver.Option) *fiberserver.Module {
	listen := func(c *fiberserver.Config) {
		c.Host = "127.0.0.1"
		c.Port = 0
	}
	route := fiberserver.WithRouter(func(app *fiber.App) {
		app.Get("/", func(c fiber.Ctx) error {
			time.Sleep(handlerTime)
			return c.SendString("ok")
		})
	})

	return fiberserver.NewModule(append([]fiberserver.Option{listen, route}, options...)...)
}

func get(t *testing.T, m *fiberserver.Module) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+testkit.WaitForAddr(t, m).String()+"/", nil)
	testza.AssertNoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	testza.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	var body map[string]any
	if resp.StatusCode != http.StatusOK {
		testza.AssertNoError(t, json.NewDecoder(resp.Body).Decode(&body))
	}
	return resp, body
}

// The policy module is listed after the fiber module: the slot constructor's
// *policy.Registry parameter orders them. The rejection reaches the module's
// error boundary as an AppError and is rendered like any other.
func TestNew_ThroughTheLimitsSlot(t *testing.T) {
	t.Parallel()

	bh := bulkhead.NewBuilder[any](1).Build()
	testza.AssertNoError(t, bh.AcquirePermit(t.Context())) // saturate the only slot

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()

	tests := map[string]struct {
		policy     failsafe.Policy[any]
		status     int
		code       string
		detail     string
		retryAfter string
	}{
		"rate limit": {ratelimiter.NewBursty[any](1, time.Minute), fiber.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "rate limit exceeded", ""},
		"bulkhead":   {bh, fiber.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "overloaded", "1"},
		"breaker":    {breaker, fiber.StatusServiceUnavailable, "UNAVAILABLE", "circuit breaker open", ""},
		"timeout":    {timeout.New[any](handlerTime / 4), fiber.StatusGatewayTimeout, "DEADLINE_EXCEEDED", "request timed out", ""},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := newServer(fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api")))
			testkit.NewRuntimeHarness(t, server, policy.NewModule(policy.WithPolicy("api", tt.policy)))

			// The rate limiter lets one request through; the bulkhead none.
			resp, body := get(t, server)
			if resp.StatusCode == fiber.StatusOK {
				resp, body = get(t, server)
			}

			testza.AssertEqual(t, tt.status, resp.StatusCode)
			testza.AssertEqual(t, "application/problem+json", resp.Header.Get(fiber.HeaderContentType))
			testza.AssertEqual(t, tt.code, body["code"])
			testza.AssertEqual(t, tt.detail, body["detail"])
			testza.AssertEqual(t, tt.retryAfter, resp.Header.Get(fiber.HeaderRetryAfter))
		})
	}
}

func TestNew_WithRegistryTakesNothingFromDI(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, policy.WithPolicy("api", ratelimiter.NewBursty[any](10, time.Minute)))
	server := newServer(fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api", resfiber.WithRegistry(reg))))
	testza.AssertNil(t, lakta.NewRuntime(server).Validate())

	testkit.NewRuntimeHarness(t, server)
	resp, _ := get(t, server)
	testza.AssertEqual(t, fiber.StatusOK, resp.StatusCode)
}

func TestNew_FailsBeforeStart(t *testing.T) {
	t.Parallel()

	// Without a policy module the dependency is unmet at validation.
	server := newServer(fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api")))
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(server).Validate(), lakta.ErrUnmetDependency))

	// An unknown policy fails Init.
	err := testkit.NewRuntimeHarness(t, server, policy.NewModule()).Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "limits")
}
