package fiberserver

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
	"golang.org/x/sync/errgroup"
)

// Module manages a Fiber HTTP server lifecycle.
type Module struct {
	config.Base[Config]
	lakta.SyncCtx

	config Config

	server    *fiber.App
	addrPort  netip.AddrPort
	routes    *RoutesRegistry
	untouched *untouched

	mu       sync.Mutex
	listener net.Listener
}

// NewModule creates a new Fiber HTTP server module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "fiber", m.config.Name, &m.config)

	return m
}

// Constructors returns the slot constructors and the routers, whose parameters
// the runtime resolves before Init.
func (m *Module) Constructors() []lakta.Constructor {
	return append(m.config.Slots.Constructors(), m.config.Routers...)
}

// Init creates the Fiber app, applies the slot pipeline and then lets the
// routers register routes. The first fiber instance to init provides the
// shared *RoutesRegistry; later instances return nil and join it.
func (m *Module) Init(ctx context.Context, h lakta.Optional[*health.Health]) (*RoutesRegistry, error) {
	pipe, err := m.config.buildPipeline(ctx)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build request pipeline")
	}

	fiberConfig := m.config.ToFiberConfig()
	if pipe.errorHandler != nil {
		if fiberConfig.ErrorHandler != nil {
			return nil, shadowedDefault("ErrorHandler", "WithErrorHandler", SlotErrorBoundary)
		}
		fiberConfig.ErrorHandler = pipe.errorHandler
	}
	if pipe.structValidator != nil {
		if fiberConfig.StructValidator != nil {
			return nil, shadowedDefault("StructValidator", "WithStructValidator", SlotValidate)
		}
		fiberConfig.StructValidator = pipe.structValidator
	}
	fiberConfig.ErrorHandler = atBoundary(fiberConfig.ErrorHandler)

	app := fiber.New(fiberConfig)

	app.Hooks().OnPreStartupMessage(func(msgData *fiber.PreStartupMessageData) error {
		msgData.PreventDefault = true
		return nil
	})

	// Not a slot: every slot and handler relies on the joined context.
	app.Use(m.joinRuntimeContext)

	for _, handler := range pipe.outer {
		app.Use(handler)
	}

	// Registered ahead of the limits, deadline and auth slots and of every
	// router, so a probe is never shed, timed out, asked for credentials or
	// shadowed by a catch-all route.
	if m.config.HealthPath != "" {
		instance, ok := h.Get()
		if !ok {
			return nil, oops.Errorf("failed to get health instance: health_path is set but no *health.Health is provided")
		}
		// HEAD is registered here too: the HEAD route fiber adds for a GET
		// route at startup would come after the inner slots.
		app.Add([]string{fiber.MethodGet, fiber.MethodHead}, m.config.HealthPath, unlogged(adaptor.HTTPHandlerFunc(instance.HandlerFunc)))
	}

	for _, handler := range pipe.inner {
		app.Use(handler)
	}

	for _, router := range m.config.Routers {
		if _, err = router.Call(ctx, app); err != nil {
			return nil, oops.Wrapf(err, "failed to register routes")
		}
	}

	mounted := m.config.mountedRoutes(app)
	for _, hook := range m.config.MountedHooks {
		if err = hook(ctx, mounted); err != nil {
			return nil, oops.Wrapf(err, "mounted-route hook failed")
		}
	}

	m.untouched = newUntouched()
	app.Server().ConnState = m.untouched.observe

	m.server = app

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

// shadowedDefault is the Init error for a WithDefaults setting the slot's own
// value would silently replace.
func shadowedDefault(field, option string, slot Slot) error {
	return oops.With("slot", slot.String()).Errorf(
		"WithDefaults sets fiber.Config.%s, which the %s slot would replace: set it with %s or ReplaceSlot(%s, ...) instead",
		field, slot, option, slot,
	)
}

// joinRuntimeContext extends the request context with the runtime one, so DI
// and the logger resolve from c.Context() in every slot and handler. It is
// also the last line of defence against a panic: SlotRecovery sits inside the
// outer slots and can be replaced, and fasthttp does not recover, so a panic
// that escapes it would take the whole process down.
func (m *Module) joinRuntimeContext(c fiber.Ctx) (err error) {
	// The first request on a connection: it is in use, shutdown must wait for it.
	if rc := c.RequestCtx(); rc.ConnRequestNum() == 1 {
		m.untouched.forget(rc.Conn())
	}

	ctx, release := lakta.JoinContext(m.RuntimeCtx(), c.Context())
	c.SetContext(ctx)

	// The error handler runs after this middleware returns and reads
	// c.Context() too: leave it what the slots put there (the span, the
	// outcome it reports, the request ID) on a context that release does not
	// cancel.
	defer func() {
		c.SetContext(context.WithoutCancel(c.Context()))
		release()

		if p := recover(); p != nil {
			slox.Error(ctx, "recovered from panic outside the recovery slot",
				slog.Any("panic", p), slog.String("stack", string(debug.Stack())))
			err = fiber.ErrInternalServerError
		}
	}()

	return c.Next() //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
}

// Start begins listening and serving HTTP requests.
func (m *Module) Start(ctx context.Context) error {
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

	stop := make(chan struct{})
	defer close(stop)

	go m.untouched.closeUntil(stop)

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
