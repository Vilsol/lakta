package fiberserver_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

func TestFiberModule_StartBindFailure(t *testing.T) {
	t.Parallel()

	// Occupy a port, then point the server at it so Listen fails.
	occupied, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = occupied.Close() })
	tcpAddr, ok := occupied.Addr().(*net.TCPAddr)
	testza.AssertTrue(t, ok)
	port := uint16(tcpAddr.Port) //nolint:gosec // OS-assigned ephemeral port fits uint16

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = port
		},
	)

	rh := testkit.NewRuntimeHarness(t, m)
	startErr := rh.Shutdown()

	testza.AssertNotNil(t, startErr)
	testza.AssertContains(t, startErr.Error(), "failed to listen")
}

func TestFiberModule_Listens(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		fiberserver.WithRouter(func(app *fiber.App) {
			app.Get("/ping", func(c fiber.Ctx) error {
				return c.SendString("pong")
			})
		}),
	)

	testkit.NewRuntimeHarness(t, m)

	addr := testkit.WaitForAddr(t, m)
	testza.AssertNotNil(t, addr)
	testza.AssertNotEqual(t, "", addr.String())
}

func TestFiberModule_ServesRoute(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		fiberserver.WithRouter(func(app *fiber.App) {
			app.Get("/ping", func(c fiber.Ctx) error {
				return c.SendString("pong")
			})
		}),
	)

	testkit.NewRuntimeHarness(t, m)

	addr := testkit.WaitForAddr(t, m)

	resp, err := http.Get("http://" + addr.String() + "/ping") //nolint:noctx
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "pong", string(body))
}

func TestFiberModule_HealthPath(t *testing.T) {
	t.Parallel()

	healthM := health.NewModule(func(c *health.Config) { c.ComponentName = healthComponent })
	fiberM := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
			c.HealthPath = "/health"
		},
	)

	// Listed after fiber: the optional *health.Health dependency orders them.
	testkit.NewRuntimeHarness(t, fiberM, healthM)

	addr := testkit.WaitForAddr(t, fiberM)

	resp, err := http.Get("http://" + addr.String() + "/health") //nolint:noctx
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
}

func TestFiberModule_HealthPathWithoutHealthFailsInit(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
			c.HealthPath = "/health"
		},
	)

	err := testkit.NewRuntimeHarness(t, m).Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "failed to get health instance")
}

// registryProbe reports what the runtime registered for *RoutesRegistry.
type registryProbe struct {
	seen chan probedRegistry
}

type probedRegistry struct {
	names  []string
	shared *fiberserver.RoutesRegistry
}

func (p *registryProbe) Init(all lakta.Instances[*fiberserver.RoutesRegistry], shared *fiberserver.RoutesRegistry) error {
	p.seen <- probedRegistry{names: all.Names(), shared: shared}
	return nil
}

func (p *registryProbe) Shutdown(context.Context) error { return nil }

func TestFiberModule_TwoInstancesShareRoutesRegistry(t *testing.T) {
	t.Parallel()

	newInstance := func(name, path string) *fiberserver.Module {
		return fiberserver.NewModule(
			fiberserver.WithName(name),
			func(c *fiberserver.Config) {
				c.Host = loopbackHost
				c.Port = 0
			},
			fiberserver.WithRouter(func(app *fiber.App) {
				app.Get(path, func(c fiber.Ctx) error { return c.SendString(name) })
			}),
		)
	}

	public := newInstance("public", "/public")
	admin := newInstance("admin", "/admin")
	probe := &registryProbe{seen: make(chan probedRegistry, 1)}

	testkit.NewRuntimeHarness(t, probe, public, admin)

	for m, path := range map[*fiberserver.Module]string{public: "/public", admin: "/admin"} {
		status, body := get(t, m, path)
		testza.AssertEqual(t, http.StatusOK, status)
		testza.AssertEqual(t, m.Name(), body)
	}

	// One registry, registered by the first instance and joined by the second.
	got := <-probe.seen
	testza.AssertEqual(t, []string{"public"}, got.names)

	snapshots := got.shared.Snapshot()
	instances := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		instances = append(instances, snapshot.Instance)
	}
	slices.Sort(instances)
	testza.AssertEqual(t, []string{"admin", "public"}, instances)
}

type greeting struct{ msg string }

const greetingMsg = "hello-di"

func newGreeting() *greeting { return &greeting{msg: greetingMsg} }

func get(t *testing.T, m *fiberserver.Module, path string) (int, string) {
	t.Helper()

	resp, err := http.Get("http://" + testkit.WaitForAddr(t, m).String() + path) //nolint:noctx
	testza.AssertNil(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)

	return resp.StatusCode, string(body)
}

func TestFiberModule_RouterReceivesDependencies(t *testing.T) {
	t.Parallel()

	var order []string

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		fiberserver.WithRouter(func(app *fiber.App, g *greeting) {
			order = append(order, "deps")
			app.Get("/deps", func(c fiber.Ctx) error { return c.SendString(g.msg) })
		}),
		fiberserver.WithRouter(func(app *fiber.App) {
			order = append(order, "plain")
			app.Get("/plain", func(c fiber.Ctx) error { return c.SendString("plain") })
		}),
		fiberserver.WithRouter(func(ctx context.Context, app *fiber.App, g *greeting) error {
			order = append(order, "ctx")
			if !lakta.HasInjector(ctx) {
				return errors.New("router ctx carries no injector")
			}
			app.Get("/ctx", func(c fiber.Ctx) error {
				// The request context still resolves DI.
				fromCtx, err := lakta.Invoke[*greeting](c.Context())
				if err != nil || fromCtx != g {
					return c.SendStatus(http.StatusInternalServerError)
				}
				return c.SendString(fromCtx.msg)
			})
			return nil
		}),
	)

	// The provider is listed after its consumer: order comes from the signature.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newGreeting))

	for path, want := range map[string]string{"/deps": greetingMsg, "/plain": "plain", "/ctx": greetingMsg} {
		status, body := get(t, m, path)
		testza.AssertEqual(t, http.StatusOK, status)
		testza.AssertEqual(t, want, body)
	}

	testza.AssertEqual(t, []string{"deps", "plain", "ctx"}, order)
}

func TestFiberModule_RouterMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		fiberserver.WithRouter(func(_ *fiber.App, _ *greeting) {}),
	)

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "greeting")
}

func TestFiberModule_RouterErrorFailsInit(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		fiberserver.WithRouter(func(_ *fiber.App) error { return errors.New("no routes for you") }),
	)

	err := lakta.InitModule(lakta.NewContext(t.Context()), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "no routes for you")
}

func TestWithRouter_RejectsOtherShapes(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { fiberserver.WithRouter("not a function") })
	testza.AssertPanics(t, func() { fiberserver.WithRouter(func(_ *greeting) {}) })
	testza.AssertPanics(t, func() { fiberserver.WithRouter(func(_ *fiber.App) *greeting { return nil }) })
}

func TestFiberModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.http.fiber.default", fiberserver.NewModule().ConfigPath())
}

func TestFiberModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", fiberserver.NewModule().Name())
	testza.AssertEqual(t, "custom", fiberserver.NewModule(fiberserver.WithName("custom")).Name())
}

func TestFiberModule_AddrNilBeforeStart(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule()
	testza.AssertNil(t, m.Addr())
}
