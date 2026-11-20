package fiberserver

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/netip"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	otelfiber "github.com/gofiber/contrib/v3/otel"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
	"golang.org/x/sync/errgroup"
)

// Module manages a Fiber HTTP server lifecycle.
type Module struct {
	config.Base[Config]
	lakta.SyncCtx

	config Config

	server   *fiber.App
	addrPort netip.AddrPort
	routes   *RoutesRegistry
	health   *health.Health

	mu       sync.Mutex
	listener net.Listener
}

// NewModule creates a new Fiber HTTP server module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "fiber", m.config.Name, &m.config)

	return m
}

// Constructors returns the routers, whose parameters the runtime resolves
// before Init.
func (m *Module) Constructors() []lakta.Constructor { return m.config.Routers }

// Init creates the Fiber app and registers middleware and routes. The first
// fiber instance to init provides the shared *RoutesRegistry; later instances
// return nil and join it.
func (m *Module) Init(ctx context.Context, h lakta.Optional[*health.Health]) (*RoutesRegistry, error) {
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
			return nil, oops.Wrapf(err, "failed to register routes")
		}
	}

	m.server = app
	m.health, _ = h.Get()

	addrPort, err := m.config.AddrPort()
	if err != nil {
		return nil, oops.Wrapf(err, "failed to parse host address")
	}
	m.addrPort = addrPort

	// Looked up here instead of taken as a parameter: every fiber instance
	// declares the registry, so depending on it would make two of them a cycle.
	if shared, sharedErr := lakta.Invoke[*RoutesRegistry](ctx); sharedErr == nil {
		m.routes = shared
		return nil, nil // a nil result declines to provide a second registry
	}

	m.routes = NewRoutesRegistry()

	return m.routes, nil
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
		if m.health == nil {
			return oops.Errorf("failed to get health instance: health_path is set but no *health.Health is provided")
		}
		m.server.Get(m.config.HealthPath, adaptor.HTTPHandlerFunc(m.health.HandlerFunc))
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
