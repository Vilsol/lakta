package fiberserver_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

func fiberData(values map[string]any) map[string]any {
	return map[string]any{"modules": map[string]any{"http": map[string]any{"fiber": map[string]any{"default": values}}}}
}

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	// strict_routing is a fiber.Config setting the passthrough used to accept.
	for _, key := range []string{"read_timout", "strict_routing"} {
		err := testkit.NewSlice(t, fiberserver.NewModule()).WithConfig(fiberData(map[string]any{key: "5s"})).Start().Shutdown()
		testza.AssertNotNil(t, err)
		testza.AssertContains(t, err.Error(), "modules.http.fiber.default."+key)
	}
}

func TestConfig_SettingsLoadFromConfig(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(fiberserver.WithRouter(func(app *fiber.App) {
		app.Post("/echo", func(c fiber.Ctx) error { return c.Send(c.Body()) })
	}))

	testkit.NewSlice(t, m).WithConfig(fiberData(map[string]any{
		hostKey:              loopbackHost,
		"port":               0,
		"body_limit":         16,
		"read_timeout":       "5s",
		"trust_proxy":        true,
		"trust_proxy_config": map[string]any{"proxies": []string{"10.0.0.0/8"}, "loopback": true},
	})).Start()

	body := strings.NewReader(strings.Repeat("x", 64))
	resp, err := http.Post("http://"+testkit.WaitForAddr(t, m).String()+"/echo", "text/plain", body) //nolint:noctx
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	testza.AssertEqual(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func TestConfig_DefaultsAreOnNewDefaultConfig(t *testing.T) {
	t.Parallel()

	c := fiberserver.NewDefaultConfig()

	testza.AssertEqual(t, 30*time.Second, c.ReadTimeout)
	testza.AssertEqual(t, 60*time.Second, c.WriteTimeout)
	testza.AssertEqual(t, 120*time.Second, c.IdleTimeout)
	testza.AssertEqual(t, fiber.DefaultBodyLimit, c.BodyLimit)
	testza.AssertEqual(t, fiber.DefaultReadBufferSize, c.ReadBufferSize)
	testza.AssertEqual(t, fiber.DefaultWriteBufferSize, c.WriteBufferSize)
	testza.AssertNil(t, c.Validate())
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	for want, option := range map[string]fiberserver.Option{
		"host":              func(c *fiberserver.Config) { c.Host = "localhost" },
		"body_limit":        func(c *fiberserver.Config) { c.BodyLimit = 0 },
		"read_buffer_size":  func(c *fiberserver.Config) { c.ReadBufferSize = 0 },
		"write_buffer_size": func(c *fiberserver.Config) { c.WriteBufferSize = -1 },
		`"not-an-ip"`:       func(c *fiberserver.Config) { c.TrustProxyConfig.Proxies = []string{"10.0.0.1", "not-an-ip"} },
		`"10.0.0.0/99"`:     func(c *fiberserver.Config) { c.TrustProxyConfig.Proxies = []string{"10.0.0.0/99"} },
	} {
		err := fiberserver.NewModule(option).ValidateConfig()
		testza.AssertNotNil(t, err, want)
		testza.AssertContains(t, err.Error(), want)
	}

	valid := fiberserver.NewModule(func(c *fiberserver.Config) {
		c.ReadTimeout = 0
		c.TrustProxyConfig.Proxies = []string{"10.0.0.1", "10.0.0.0/8", "fd00::/8"}
	})
	testza.AssertNil(t, valid.ValidateConfig())
}
