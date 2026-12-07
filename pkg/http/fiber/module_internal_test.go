package fiberserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
)

var (
	_ lakta.SyncModule        = (*Module)(nil)
	_ lakta.Configurable      = (*Module)(nil)
	_ lakta.NamedModule       = (*Module)(nil)
	_ lakta.ConstructorHolder = (*Module)(nil)
)

func injectRuntimeCtx(m *Module, ctx context.Context) {
	rv := reflect.ValueOf(&m.SyncCtx).Elem()
	f := rv.FieldByName("ctx")
	reflect.NewAt(f.Type(), f.Addr().UnsafePointer()).Elem().Set(reflect.ValueOf(ctx))
}

func TestStart_DoesNotStopServerOnContextCancel(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(context.Background())
	m := NewModule(
		func(c *Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		WithRouter(func(app *fiber.App) {
			app.Get("/ping", func(c fiber.Ctx) error {
				return c.SendStatus(http.StatusOK)
			})
		}),
	)
	injectRuntimeCtx(m, ctx)
	testza.AssertNoError(t, lakta.InitModule(ctx, m))

	startCtx, cancelStart := context.WithCancel(ctx)
	startErr := make(chan error, 1)
	go func() {
		startErr <- m.Start(startCtx)
	}()

	// Poll until server is listening.
	var addr net.Addr
	for i := range 50 {
		addr = m.Addr()
		if addr != nil {
			break
		}
		if i == 49 {
			t.Fatal("server did not start listening within timeout")
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancelStart()

	select {
	case err := <-startErr:
		testza.AssertNil(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after context cancel")
	}

	// Server must still be serving — a fresh GET /ping must succeed.
	reqCtx, reqCancel := context.WithTimeout(ctx, 2*time.Second)
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://"+addr.String()+"/ping", nil)
	testza.AssertNoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	testza.AssertNoError(t, err)
	if resp != nil {
		_ = resp.Body.Close()
		testza.AssertEqual(t, http.StatusOK, resp.StatusCode)
	}

	testza.AssertNoError(t, m.Shutdown(context.Background()))
}

func TestToFiberConfig_AppliesGenerousTimeoutDefaults(t *testing.T) {
	t.Parallel()

	c := NewConfig()
	cfg := c.ToFiberConfig()

	testza.AssertEqual(t, 30*time.Second, cfg.ReadTimeout)
	testza.AssertEqual(t, 60*time.Second, cfg.WriteTimeout)
	testza.AssertEqual(t, 120*time.Second, cfg.IdleTimeout)
}

func TestWithDefaults_SeedsFieldsAndLaterSettingsWin(t *testing.T) {
	t.Parallel()

	c := NewConfig(
		WithDefaults(fiber.Config{ReadTimeout: 5 * time.Second, IdleTimeout: 9 * time.Second, ServerHeader: "lakta"}),
		func(c *Config) {
			c.WriteTimeout = 0
			c.IdleTimeout = 7 * time.Second
		},
	)
	cfg := c.ToFiberConfig()

	testza.AssertEqual(t, 5*time.Second, cfg.ReadTimeout)     // a Config field: WithDefaults becomes its code default
	testza.AssertEqual(t, 7*time.Second, cfg.IdleTimeout)     // set after WithDefaults, as config loading would
	testza.AssertEqual(t, "lakta", cfg.ServerHeader)          // no Config field, used as given
	testza.AssertEqual(t, time.Duration(0), cfg.WriteTimeout) // an explicit zero is kept
	testza.AssertEqual(t, NewDefaultConfig().BodyLimit, cfg.BodyLimit)
}

type requestKey struct{}

type runtimeValue struct{ name string }

func TestJoinRuntimeContext_KeepsRequestContext(t *testing.T) {
	t.Parallel()

	runtimeCtx := lakta.NewContext(t.Context())
	lakta.ProvideValue(runtimeCtx, &runtimeValue{name: "from-di"})

	m := NewModule()
	injectRuntimeCtx(m, runtimeCtx)

	app := fiber.New()
	// Stands in for anything that ran before the module's middleware and
	// stored something in the request context.
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(context.WithValue(c.Context(), requestKey{}, "from-request"))
		return c.Next()
	})
	app.Use(m.joinRuntimeContext)
	app.Get("/", func(c fiber.Ctx) error {
		fromRequest, _ := c.Context().Value(requestKey{}).(string)

		fromDI, err := lakta.Invoke[*runtimeValue](c.Context())
		if err != nil {
			return err
		}

		return c.SendString(fromRequest + " " + fromDI.name)
	})

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "from-request from-di", string(body))
}

func TestJoinRuntimeContext_ErrorHandlerSeesLiveContext(t *testing.T) {
	t.Parallel()

	runtimeCtx := lakta.NewContext(t.Context())
	lakta.ProvideValue(runtimeCtx, &runtimeValue{name: "from-di"})

	m := NewModule()
	injectRuntimeCtx(m, runtimeCtx)

	app := fiber.New(fiber.Config{ErrorHandler: func(c fiber.Ctx, _ error) error {
		if c.Context().Err() != nil {
			return c.SendString("cancelled")
		}
		return c.SendString(lakta.MustInvoke[*runtimeValue](c.Context()).name)
	}})
	app.Use(m.joinRuntimeContext)
	app.Get("/", func(fiber.Ctx) error { return fiber.ErrTeapot })

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "from-di", string(body))
}
