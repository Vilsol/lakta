// Package actuator mounts a Spring-Actuator-equivalent debug/introspection
// surface (modules, startup, routes, health, info, config, pprof, expvar,
// goroutine dump, DI graph, live log-level control) on its own loopback fiber
// listener. All dependencies are optional so it degrades gracefully: an absent
// source makes its endpoint return 501/empty rather than fail boot.
package actuator

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	slogmod "github.com/Vilsol/lakta/pkg/logging/slog"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"github.com/hellofresh/health-go/v5"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// Module is the actuator [SyncModule].
type Module struct {
	config.Base[Config]

	config Config

	app      *fiber.App // private instance, or nil when WithMount is used
	addrPort netip.AddrPort
	mu       sync.Mutex
	listener net.Listener

	redactor *Redactor

	// Optional dependencies taken by Init; nil when the source is absent.
	runtimeInfo     *lakta.RuntimeInfo
	health          *health.Health
	koanf           *koanf.Koanf
	routes          *fiberserver.RoutesRegistry
	levelController slogmod.LevelController
	configModule    *config.Module
}

// NewModule creates a new actuator module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryDebug, "actuator", m.config.Name, &m.config)

	return m
}

// Enabled reports whether configuration switched the module on; the runtime
// skips it entirely otherwise.
func (m *Module) Enabled() bool { return m.config.Enabled }

// Init takes its optional sources from DI, builds the private *fiber.App (or the
// WithMount target), registers all endpoint handlers under BasePath, and applies
// the fail-closed security model.
func (m *Module) Init(
	ctx context.Context,
	runtimeInfo lakta.Optional[*lakta.RuntimeInfo],
	h lakta.Optional[*health.Health],
	k lakta.Optional[*koanf.Koanf],
	routes lakta.Optional[*fiberserver.RoutesRegistry],
	levelController lakta.Optional[slogmod.LevelController],
	configModule lakta.Optional[*config.Module],
) error {
	redactor, err := m.config.SecretRedactor()
	if err != nil {
		return oops.Wrapf(err, "failed to build secret redactor")
	}
	m.redactor = redactor

	m.runtimeInfo, _ = runtimeInfo.Get()
	m.health, _ = h.Get()
	m.koanf, _ = k.Get()
	m.routes, _ = routes.Get()
	m.levelController, _ = levelController.Get()
	m.configModule, _ = configModule.Get()

	if secErr := m.applySecurity(ctx); secErr != nil {
		return secErr
	}

	if m.config.Mount != nil {
		m.registerHandlers(m.config.Mount.Group(m.config.BasePath))
		return nil
	}

	app := fiber.New()
	app.Hooks().OnPreStartupMessage(func(msgData *fiber.PreStartupMessageData) error {
		msgData.PreventDefault = true
		return nil
	})
	m.registerHandlers(app.Group(m.config.BasePath))
	m.app = app

	addrPort, err := m.config.addrPort()
	if err != nil {
		return oops.Wrapf(err, "failed to parse actuator address")
	}
	m.addrPort = addrPort

	return nil
}

// Start listens on Host:Port with graceful shutdown, mirroring pkg/http/fiber
// (incl. OnPreStartupMessage suppression). When WithMount delegated serving to
// the host app there is nothing to serve, but it still blocks: the runtime
// shuts the service down as soon as any sync module returns.
func (m *Module) Start(ctx context.Context) error {
	if m.app == nil {
		<-ctx.Done()
		return nil
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.addrPort.String())
	if err != nil {
		return oops.Wrapf(err, "failed to listen on %s", m.addrPort)
	}

	m.mu.Lock()
	m.listener = listener
	m.mu.Unlock()

	slox.Info(ctx, "actuator server started", slog.String("address", m.addrPort.String()))

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- m.app.Listener(listener)
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-serveErr:
		return oops.Wrapf(err, "actuator server failed")
	}
}

// Shutdown drains the private listener.
func (m *Module) Shutdown(ctx context.Context) error {
	if m.app == nil {
		return nil
	}
	return oops.Wrapf(m.app.ShutdownWithContext(ctx), "failed to shutdown actuator server")
}

// Addr returns the listener's network address, or nil before Start.
func (m *Module) Addr() net.Addr {
	m.mu.Lock()
	listener := m.listener
	m.mu.Unlock()

	if listener == nil {
		return nil
	}
	return listener.Addr()
}
