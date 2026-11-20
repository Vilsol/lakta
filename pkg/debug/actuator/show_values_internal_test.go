package actuator

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
)

const (
	configURL   = "/debug/config"
	infoURL     = "/debug/info"
	tokenHeader = "X-Test-Token"
	tokenValue  = "let-me-in"
	hostHeader  = "X-Host-Middleware"
	secretGroup = "store"
	secretKey   = "api_key"
	secretValue = "hunter2"
	archSetting = "GOARCH"
)

// tokenAuth lets requests carrying the test token through and hands every
// other one to reject, so one module serves both kinds of caller.
func tokenAuth(reject fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		if c.Get(tokenHeader) == tokenValue {
			return c.Next()
		}
		return reject(c)
	}
}

func rejectWithError(_ fiber.Ctx) error {
	return fiber.NewError(fiber.StatusUnauthorized, "denied")
}

func rejectWithResponse(c fiber.Ctx) error {
	c.Set(fiber.HeaderWWWAuthenticate, "Basic")
	return c.Status(fiber.StatusUnauthorized).SendString("denied") //nolint:wrapcheck // test middleware
}

// showValuesModule initializes an actuator over a config holding one secret,
// with GOARCH treated as a secret so /info has something to mask.
func showValuesModule(t *testing.T, mode string, opts ...Option) *Module {
	t.Helper()

	h := testkit.NewHarness(t).WithData(map[string]any{secretGroup: map[string]any{secretKey: secretValue}})
	act := NewModule(append([]Option{func(c *Config) {
		c.Enabled = true
		c.ShowValues = mode
		c.RedactPatterns = []string{archSetting}
	}}, opts...)...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), act))

	return act
}

func request(t *testing.T, app *fiber.App, url string, withToken bool) *http.Response {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if withToken {
		req.Header.Set(tokenHeader, tokenValue)
	}
	resp, err := app.Test(req)
	testza.AssertNoError(t, err)

	return resp
}

func configSecret(t *testing.T, resp *http.Response) any {
	t.Helper()

	group, _ := decodeJSON[ConfigResponse](t, resp).Values[secretGroup].(map[string]any)
	return group[secretKey]
}

func shownOrMasked(shown bool, value string) string {
	if shown {
		return value
	}
	return redactMask
}

func TestShowValues(t *testing.T) {
	t.Parallel()

	auths := map[string]fiber.Handler{
		"no auth":             nil,
		"auth rejecting":      tokenAuth(rejectWithError),
		"auth writing a deny": tokenAuth(rejectWithResponse),
	}

	for _, mode := range []string{ShowNever, ShowAlways, ShowWhenAuthorized} {
		for authName, auth := range auths {
			for _, withToken := range []bool{false, true} {
				passes := auth != nil && withToken
				name := mode + "/" + authName + "/token=" + strconv.FormatBool(withToken)

				t.Run(name, func(t *testing.T) {
					t.Parallel()

					act := showValuesModule(t, mode, WithAuth(auth))

					// Open endpoints answer everyone; only the masking depends on auth.
					openShown := mode == ShowAlways || (mode == ShowWhenAuthorized && passes)

					resp := request(t, act.app, configURL, withToken)
					testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
					testza.AssertEqual(t, "", resp.Header.Get(fiber.HeaderWWWAuthenticate))
					testza.AssertEqual(t, shownOrMasked(openShown, secretValue), configSecret(t, resp))

					resp = request(t, act.app, infoURL, withToken)
					testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
					info := decodeJSON[InfoResponse](t, resp)
					testza.AssertEqual(t, shownOrMasked(openShown, runtime.GOARCH), info.Settings[archSetting])

					// No shipped endpoint both redacts and requires auth, so mount the
					// config handler on a path that does.
					wrapped := fiber.New()
					act.getRedacted(wrapped, epGoroutine, act.handleConfig)

					resp = request(t, wrapped, epGoroutine, withToken)
					if !passes {
						testza.AssertEqual(t, http.StatusUnauthorized, resp.StatusCode)
						return
					}
					testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
					testza.AssertEqual(t, shownOrMasked(mode != ShowNever, secretValue), configSecret(t, resp))
				})
			}
		}
	}
}

// A rejected probe must leave no trace of the rejection, yet keep what the
// host app's own middleware put on the response before the actuator ran.
func TestShowValuesProbeRestoresHostResponse(t *testing.T) {
	t.Parallel()

	host := fiber.New()
	host.Use(func(c fiber.Ctx) error {
		c.Set(hostHeader, "kept")
		return c.Next()
	})
	showValuesModule(t, ShowWhenAuthorized, WithAuth(tokenAuth(rejectWithResponse)), WithMount(host))

	resp := request(t, host, configURL, false)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
	testza.AssertEqual(t, "kept", resp.Header.Get(hostHeader))
	testza.AssertEqual(t, "", resp.Header.Get(fiber.HeaderWWWAuthenticate))
	testza.AssertEqual(t, redactMask, configSecret(t, resp))

	resp = request(t, host, configURL, true)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
	testza.AssertEqual(t, "kept", resp.Header.Get(hostHeader))
	testza.AssertEqual(t, secretValue, configSecret(t, resp))
}

// when_authorized without auth fails closed, so it is accepted with a warning
// rather than refused.
func TestShowValuesWhenAuthorizedWithoutAuthWarns(t *testing.T) {
	t.Parallel()

	logged := func(opts ...Option) string {
		var buf bytes.Buffer
		act := NewModule(append([]Option{func(c *Config) { c.ShowValues = ShowWhenAuthorized }}, opts...)...)
		testza.AssertNil(t, act.ValidateConfig())
		act.warnInsecure(slox.Into(t.Context(), slog.New(slog.NewTextHandler(&buf, nil))))
		return buf.String()
	}

	testza.AssertContains(t, logged(), "show_values=when_authorized")
	testza.AssertNotContains(t, logged(WithAuth(passAuth)), "show_values=when_authorized")
}
