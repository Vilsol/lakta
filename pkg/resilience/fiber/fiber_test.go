package resfiber_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	resfiber "github.com/Vilsol/lakta/pkg/resilience/fiber"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/gofiber/fiber/v3"
)

func newRegistry(t *testing.T, options ...policy.Option) *policy.Registry {
	t.Helper()
	h := testkit.NewHarness(t)
	m := policy.NewModule(options...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

	reg, err := lakta.Invoke[*policy.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	return reg
}

//nolint:unparam // policyName is a helper knob even though current callers all pass "api"
func newApp(t *testing.T, reg *policy.Registry, policyName string) *fiber.App {
	t.Helper()
	middleware, err := resfiber.Middleware(reg, policyName)
	testza.AssertNoError(t, err)

	app := fiber.New()
	app.Use(middleware)
	app.Get("/", func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	return app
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
		app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })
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
// error boundary as a *fiber.Error and keeps its status.
func TestNew_ThroughTheLimitsSlot(t *testing.T) {
	t.Parallel()

	bh := bulkhead.NewBuilder[any](1).Build()
	testza.AssertNoError(t, bh.AcquirePermit(t.Context())) // saturate the only slot

	tests := map[string]struct {
		policy failsafe.Policy[any]
		status int
		code   string
		detail string
	}{
		"rate limit": {ratelimiter.NewBursty[any](1, time.Minute), fiber.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "rate limit exceeded"},
		"bulkhead":   {bh, fiber.StatusServiceUnavailable, "UNAVAILABLE", "overloaded"},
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
