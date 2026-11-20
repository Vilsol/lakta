package fiberserver

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/netip"
	"reflect"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	otelfiber "github.com/gofiber/contrib/v3/otel"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/hellofresh/health-go/v5"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"golang.org/x/sync/errgroup"
)

// Module manages a Fiber HTTP server lifecycle.
type Module struct {
	lakta.NamedBase
	lakta.SyncCtx

	config Config

	server   *fiber.App
	addrPort netip.AddrPort
	routes   *RoutesRegistry

	mu       sync.Mutex
	listener net.Listener
}

// NewModule creates a new Fiber HTTP server module with the given options.
func NewModule(options ...Option) *Module {
	cfg := NewConfig(options...)
	return &Module{
		NamedBase: lakta.NewNamedBase(cfg.Name),
		config:    cfg,
	}
}

// ConfigPath returns the koanf path for this module's configuration.
func (m *Module) ConfigPath() string {
	return config.ModulePath(config.CategoryHTTP, "fiber", m.config.Name)
}

// LoadConfig loads configuration from koanf.
func (m *Module) LoadConfig(k *koanf.Koanf) error {
	return m.config.LoadFromKoanf(k, m.ConfigPath())
}

// DescribeConfig returns the config loaded from k without changing the module.
func (m *Module) DescribeConfig(k *koanf.Koanf) (any, error) {
	cfg := m.config
	err := cfg.LoadFromKoanf(k, m.ConfigPath())
	return cfg, err
}

// Init loads configuration, creates the Fiber app, and registers middleware and routes.
func (m *Module) Init(ctx context.Context) error {
	app := fiber.New(m.config.ToFiberConfig())

	app.Hooks().OnPreStartupMessage(func(msgData *fiber.PreStartupMessageData) error {
		msgData.PreventDefault = true
		return nil
	})

	app.Use(recover.New(recover.Config{
		EnableStackTrace: true,
	}))

	app.Use(otelfiber.Middleware())

	app.Use(m.joinRuntimeContext)

	for _, router := range m.config.Routers {
		if _, err := router.Call(ctx, app); err != nil {
			return oops.Wrapf(err, "failed to register routes")
		}
	}

	m.server = app

	// Provide-if-absent a single shared routes registry: a type can only be
	// provided once, so the first fiber instance to init seeds the one
	// registry and every instance appends its snapshot at Start. Guarded for
	// bare test contexts that carry no injector.
	if lakta.HasInjector(ctx) {
		reg, regErr := lakta.Invoke[*RoutesRegistry](ctx)
		if regErr != nil {
			reg = NewRoutesRegistry()
			lakta.ProvideValue(ctx, reg)
		}
		m.routes = reg
	}

	addrPort, err := m.config.AddrPort()
	if err != nil {
		return oops.Wrapf(err, "failed to parse host address")
	}
	m.addrPort = addrPort

	return nil
}

// joinRuntimeContext extends the request context with the runtime one, so DI
// and the logger resolve from c.Context() without dropping request-scoped
// values set by earlier middleware.
func (m *Module) joinRuntimeContext(c fiber.Ctx) error {
	ctx, release := lakta.JoinContext(m.RuntimeCtx(), c.Context())
	c.SetContext(ctx)

	// The error handler runs after this middleware returns and reads
	// c.Context() too: leave it the same values on a context that release
	// does not cancel.
	defer func() {
		c.SetContext(context.WithoutCancel(ctx))
		release()
	}()

	return c.Next() //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
}

// Start begins listening and serving HTTP requests.
func (m *Module) Start(ctx context.Context) error {
	if m.config.HealthPath != "" {
		h, err := lakta.Invoke[*health.Health](ctx)
		if err != nil {
			return oops.Wrapf(err, "failed to get health instance")
		}
		m.server.Get(m.config.HealthPath, adaptor.HTTPHandlerFunc(h.HandlerFunc))
	}

	// Routes are fully registered by now; publish this instance's snapshot to
	// the shared registry so consumers can aggregate across all fiber instances.
	if m.routes != nil {
		m.routes.Append(RoutesSnapshot{Instance: m.config.Name, Routes: m.server.GetRoutes()})
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.addrPort.String())
	if err != nil {
		return oops.Wrapf(err, "failed to listen on %s", m.addrPort)
	}

	m.mu.Lock()
	m.listener = listener
	m.mu.Unlock()

	tlsConfig, err := m.config.ResolveTLS()
	if err != nil {
		return oops.Wrapf(err, "failed to resolve TLS config")
	}

	serveListener := listener
	scheme := "http"
	if tlsConfig != nil {
		serveListener = tls.NewListener(listener, tlsConfig)
		scheme = "https"
	}

	slox.Info(ctx, "fiber http server started",
		slog.String("address", m.addrPort.String()), slog.String("scheme", scheme))

	var wg errgroup.Group

	wg.Go(func() error {
		return oops.Wrapf(m.server.Listener(serveListener), "failed to start fiber http server")
	})

	startDone := make(chan error, 1)
	go func() {
		startDone <- wg.Wait()
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-startDone:
		if err != nil {
			return err
		}
	}

	return nil
}

// Dependencies declares what this module needs from DI before Init: whatever
// its routers take as parameters, and optionally the config.
func (m *Module) Dependencies() ([]reflect.Type, []reflect.Type) {
	return lakta.DependenciesOf(m.config.Routers...), []reflect.Type{
		reflect.TypeFor[*koanf.Koanf](),
	}
}

// Shutdown gracefully drains in-flight requests, honoring the context deadline.
func (m *Module) Shutdown(ctx context.Context) error {
	if m.server == nil {
		return nil
	}
	return oops.Wrapf(m.server.ShutdownWithContext(ctx), "failed to shutdown fiber http server")
}

// Addr returns the listener's network address, or nil if the server has not started yet.
func (m *Module) Addr() net.Addr {
	m.mu.Lock()
	listener := m.listener
	m.mu.Unlock()

	if listener == nil {
		return nil
	}
	return listener.Addr()
}
