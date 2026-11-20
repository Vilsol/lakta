package actuator

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	slogmod "github.com/Vilsol/lakta/pkg/logging/slog"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"github.com/hellofresh/health-go/v5"
)

const (
	typeKoanf      = "*koanf.Koanf"
	typeClientConn = "*grpc.ClientConn"
	loopbackHost   = "127.0.0.1"
	localhost      = "localhost"
	debugCategory  = "debug"
)

type fakeLevelController struct{ lvl slog.Level }

func (f *fakeLevelController) SetLevel(l slog.Level) { f.lvl = l }
func (f *fakeLevelController) Level() slog.Level     { return f.lvl }

type demoService struct{}

func decodeJSON[T any](t *testing.T, resp *http.Response) T { //nolint:ireturn
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	var out T
	testza.AssertNoError(t, json.Unmarshal(body, &out))
	return out
}

func TestConfigEndpointRedactsSecret(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t).WithData(map[string]any{
		"database": map[string]any{
			"host":     localhost, //nolint:goconst
			"password": "s3cret",  //nolint:goconst
		},
	})

	act := NewModule(func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), act))

	resp, err := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/config", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	out := decodeJSON[ConfigResponse](t, resp)
	db, ok := out.Values["database"].(map[string]any)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, redactMask, db["password"])
	testza.AssertEqual(t, localhost, db["host"])
}

func TestRoutesEndpointAggregatesInstances(t *testing.T) {
	t.Parallel()

	reg := fiberserver.NewRoutesRegistry()
	reg.Append(fiberserver.RoutesSnapshot{Instance: "public", Routes: []fiber.Route{{Method: "GET", Path: "/pub"}}})
	reg.Append(fiberserver.RoutesSnapshot{Instance: "internal", Routes: []fiber.Route{{Method: "POST", Path: "/int"}}})

	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), reg)

	act := NewModule(func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), act))

	resp, err := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/routes", nil))
	testza.AssertNoError(t, err)

	out := decodeJSON[RoutesResponse](t, resp)
	testza.AssertEqual(t, 2, len(out.Instances))

	names := map[string]bool{}
	for _, inst := range out.Instances {
		names[inst.Instance] = true
	}
	testza.AssertTrue(t, names["public"])
	testza.AssertTrue(t, names["internal"])
}

func TestInfoEndpoint(t *testing.T) {
	t.Parallel()

	act, err := initModule(t, func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, err)

	resp, testErr := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/info", nil))
	testza.AssertNoError(t, testErr)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	out := decodeJSON[InfoResponse](t, resp)
	testza.AssertNotEqual(t, "", out.GoVersion)
}

func TestHealthEndpointProxyAndAbsent(t *testing.T) {
	t.Parallel()

	// Absent: 501.
	act, err := initModule(t, func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, err)
	resp, testErr := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/health", nil))
	testza.AssertNoError(t, testErr)
	testza.AssertEqual(t, http.StatusNotImplemented, resp.StatusCode)

	// Present: proxied.
	hh, hErr := health.New()
	testza.AssertNoError(t, hErr)
	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), hh)
	act2 := NewModule(func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), act2))
	resp2, testErr2 := act2.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/health", nil))
	testza.AssertNoError(t, testErr2)
	testza.AssertEqual(t, http.StatusOK, resp2.StatusCode)
}

func TestLoggersEndpointFlipsLevel(t *testing.T) {
	t.Parallel()

	fake := &fakeLevelController{lvl: slog.LevelInfo}
	h := testkit.NewHarness(t)
	lakta.ProvideValue[slogmod.LevelController](h.Ctx(), fake)

	act := NewModule(func(c *Config) { c.Enabled = true }, WithAuth(passAuth))
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), act))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/debug/loggers", strings.NewReader("level=debug"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := act.app.Test(req)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	out := decodeJSON[LoggersResponse](t, resp)
	testza.AssertEqual(t, "debug", out.Level)
	testza.AssertEqual(t, slog.LevelDebug, fake.lvl)
}

func diFixture() []lakta.ModuleInfo {
	return []lakta.ModuleInfo{
		{Type: "*config.Module", InitOrder: 0, Provides: []string{typeKoanf}},
		{Type: "*pgx.Module", Name: "main", InitOrder: 1, Provides: []string{"*pgxpool.Pool"}, Requires: []string{typeKoanf}},
		{Type: "*app.Module", InitOrder: 2, Requires: []string{"*pgxpool.Pool"}, Optional: []string{typeKoanf, "*health.Health"}},
	}
}

func TestRenderDIGraphMermaid(t *testing.T) {
	t.Parallel()

	want := `graph LR
  m0["*config.Module"]
  m1["*pgx.Module (main)"]
  m2["*app.Module"]
  m1 -->|"*koanf.Koanf"| m0
  m2 -->|"*pgxpool.Pool"| m1
  m2 -.->|"*koanf.Koanf"| m0
`
	// Repeated renders guard against map-iteration order leaking into the output.
	for range 20 {
		testza.AssertEqual(t, want, renderDIGraph(diFixture(), "mermaid"))
	}
}

func TestRenderDIGraphDOT(t *testing.T) {
	t.Parallel()

	want := `digraph di {
  m0 [label="*config.Module"];
  m1 [label="*pgx.Module (main)"];
  m2 [label="*app.Module"];
  m1 -> m0 [label="*koanf.Koanf"];
  m2 -> m1 [label="*pgxpool.Pool"];
  m2 -> m0 [label="*koanf.Koanf", style=dashed];
}
`
	for range 20 {
		testza.AssertEqual(t, want, renderDIGraph(diFixture(), "dot"))
	}
}

func TestRenderDIGraphSkipsSelfAndFansOutToDuplicateProviders(t *testing.T) {
	t.Parallel()

	graph := renderDIGraph([]lakta.ModuleInfo{
		{Type: "*grpc.Module", Name: "a", InitOrder: 0, Provides: []string{typeClientConn}, Optional: []string{typeClientConn}},
		{Type: "*grpc.Module", Name: "b", InitOrder: 1, Provides: []string{typeClientConn}},
		{Type: "*app.Module", InitOrder: 2, Requires: []string{typeClientConn}},
	}, "mermaid")

	testza.AssertFalse(t, strings.Contains(graph, "m0 -.->|\"*grpc.ClientConn\"| m0"))
	testza.AssertTrue(t, strings.Contains(graph, "m0 -.->|\"*grpc.ClientConn\"| m1"))
	testza.AssertTrue(t, strings.Contains(graph, "m2 -->|\"*grpc.ClientConn\"| m0\n  m2 -->|\"*grpc.ClientConn\"| m1\n"))
}

func TestDIEndpointRendersModuleGraph(t *testing.T) {
	t.Parallel()

	svc := reflect.TypeFor[*demoService]()
	provider := testkit.NewMockProviderModule()
	provider.ProvidesTypes = []reflect.Type{svc}
	required := testkit.NewMockProviderModule()
	required.RequiredDeps = []reflect.Type{svc}
	optional := testkit.NewMockProviderModule()
	optional.OptionalDeps = []reflect.Type{svc}
	act := NewModule(func(c *Config) {
		c.Enabled = true
		c.Host = loopbackHost
		c.Port = 0
	})

	testkit.NewRuntimeHarness(t, provider, required, optional, act)
	testkit.WaitForAddr(t, act)

	resp, err := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/di", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	out := decodeJSON[DIResponse](t, resp)
	testza.AssertEqual(t, "mermaid", out.Format)
	testza.AssertTrue(t, strings.HasPrefix(out.Graph, "graph LR\n  m0[\"*testkit.MockProviderModule\"]\n"))
	testza.AssertTrue(t, strings.Contains(out.Graph, "m3[\"*actuator.Module (default)\"]"))
	testza.AssertTrue(t, strings.Contains(out.Graph, "m1 -->|\"*actuator.demoService\"| m0\n"))
	testza.AssertTrue(t, strings.Contains(out.Graph, "m2 -.->|\"*actuator.demoService\"| m0\n"))

	respDOT, errDOT := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/di?format=dot", nil))
	testza.AssertNoError(t, errDOT)

	dot := decodeJSON[DIResponse](t, respDOT)
	testza.AssertEqual(t, "dot", dot.Format)
	testza.AssertTrue(t, strings.HasPrefix(dot.Graph, "digraph di {\n"))
	testza.AssertTrue(t, strings.Contains(dot.Graph, "m1 -> m0 [label=\"*actuator.demoService\"];\n"))
	testza.AssertTrue(t, strings.Contains(dot.Graph, "m2 -> m0 [label=\"*actuator.demoService\", style=dashed];\n"))
}

func TestDIEndpointWithoutRuntimeInfo(t *testing.T) {
	t.Parallel()

	act, err := initModule(t, func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, err)

	resp, testErr := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/di", nil))
	testza.AssertNoError(t, testErr)
	testza.AssertEqual(t, http.StatusNotImplemented, resp.StatusCode)
}

func TestModulesAndStartupEndpoints(t *testing.T) {
	t.Parallel()

	act := NewModule(func(c *Config) {
		c.Enabled = true
		c.Host = loopbackHost
		c.Port = 0
	})
	mock := testkit.NewMockModule()

	rh := testkit.NewRuntimeHarness(t, mock, act)
	testkit.WaitForAddr(t, act)

	resp, err := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/modules", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	modules := decodeJSON[ModulesResponse](t, resp)
	testza.AssertTrue(t, len(modules.Modules) >= 2)

	foundActuator := false
	for _, mv := range modules.Modules {
		testza.AssertNotEqual(t, "", mv.State)
		testza.AssertNotEqual(t, "", mv.Lifecycle)
		if strings.Contains(mv.Type, "actuator") {
			foundActuator = true
		}
	}
	testza.AssertTrue(t, foundActuator)

	resp2, err2 := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/startup", nil))
	testza.AssertNoError(t, err2)
	startup := decodeJSON[StartupResponse](t, resp2)
	testza.AssertTrue(t, len(startup.Entries) >= 2)

	_ = rh
}

// runUntilCancelled asserts a runtime of the given modules stays up until its
// context is cancelled, rather than exiting because a sync module returned.
func runUntilCancelled(t *testing.T, modules ...lakta.Module) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- lakta.NewRuntime(modules...).RunContext(ctx) }()

	select {
	case err := <-done:
		t.Fatalf("runtime exited before cancellation: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	cancel()

	select {
	case err := <-done:
		testza.AssertNoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not stop after cancellation")
	}
}

func blockingSyncModule() *testkit.MockSyncModule {
	m := testkit.NewMockSyncModule()
	m.BlockStart = make(chan struct{})
	return m
}

func TestDisabledModuleIsSkippedAndKeepsRuntimeRunning(t *testing.T) {
	t.Parallel()

	act := NewModule()
	testza.AssertFalse(t, act.Enabled())

	app := blockingSyncModule()
	runUntilCancelled(t, act, app)

	testza.AssertEqual(t, int32(1), app.StartCalls.Load())
	testza.AssertNil(t, act.redactor)
	testza.AssertNil(t, act.app)
	testza.AssertNil(t, act.Addr())
}

func TestMountedModuleKeepsRuntimeRunning(t *testing.T) {
	t.Parallel()

	host := fiber.New()
	act := NewModule(func(c *Config) { c.Enabled = true }, WithMount(host))
	testza.AssertTrue(t, act.Enabled())

	app := blockingSyncModule()
	runUntilCancelled(t, act, app)

	testza.AssertEqual(t, int32(1), app.StartCalls.Load())
	testza.AssertNil(t, act.app)

	resp, err := host.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/info", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
}
