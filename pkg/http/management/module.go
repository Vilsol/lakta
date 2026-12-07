package management

import (
	"context"
	stderrors "errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/samber/oops"
)

const (
	statusOK = `{"status":"OK"}`
	// The shape health-go answers with, so a probe log reads the same either way.
	statusDraining = `{"status":"Unavailable","failures":{"lifecycle":"draining: the service is shutting down"}}`
)

// Module serves /health, /ready and /metrics.
type Module struct {
	config.Base[Config]

	config Config

	handler  http.Handler
	addrPort netip.AddrPort

	mu       sync.Mutex
	server   *http.Server
	listener net.Listener
}

// NewModule creates a new management server module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "management", m.config.Name, &m.config)

	return m
}

// Init builds the routes. /ready runs every check registered on *health.Health
// at request time, so checks added after Init (lazy clients) are included.
// Without *health.Health, /ready answers OK until the service starts draining;
// without a registry, /metrics 404s. /health is liveness and never changes.
//
// /metrics answers in the OpenMetrics format to a scraper that asks for it:
// the only format that carries exemplars, the trace IDs on histogram buckets
// that lead from a latency panel to a trace.
func (m *Module) Init(
	h lakta.Optional[*health.Health],
	metrics lakta.Optional[*prometheus.Registry],
	lifecycle lakta.Optional[*lakta.Lifecycle],
) error {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(statusOK))
	})

	if checks, ok := h.Get(); ok {
		mux.Handle("GET /ready", checks.Handler())
	} else {
		l, _ := lifecycle.Get()

		mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			// With a registry its lifecycle check says this; here nothing else would.
			if l != nil && l.Draining() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(statusDraining))

				return
			}

			_, _ = w.Write([]byte(statusOK))
		})
	}

	if reg, ok := metrics.Get(); ok {
		mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg, EnableOpenMetrics: true}))
	}

	addrPort, err := m.config.AddrPort()
	if err != nil {
		return oops.Wrapf(err, "failed to parse host address")
	}

	m.addrPort = addrPort
	m.handler = mux

	return nil
}

// Start listens and serves until ctx is done.
func (m *Module) Start(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.addrPort.String())
	if err != nil {
		return oops.Wrapf(err, "failed to listen on %s", m.addrPort)
	}

	server := m.config.HTTPServer()
	server.Handler = m.handler

	m.mu.Lock()
	m.listener = listener
	m.server = server
	m.mu.Unlock()

	slox.Info(ctx, "management server started", slog.String("address", m.addrPort.String()))

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	select {
	case <-ctx.Done():
		return nil
	case err := <-serveErr:
		if stderrors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return oops.Wrapf(err, "failed to serve management server")
	}
}

// Shutdown stops the server.
func (m *Module) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()

	if srv == nil {
		return nil
	}

	return oops.Wrapf(srv.Shutdown(ctx), "failed to shut down management server")
}

// Addr returns the listener's network address, or nil before Start.
func (m *Module) Addr() net.Addr {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.listener == nil {
		return nil
	}
	return m.listener.Addr()
}
