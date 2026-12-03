package connect

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"sync"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"golang.org/x/sync/errgroup"
)

// Module manages a Connect-RPC (net/http) server lifecycle. One handler serves
// Connect, gRPC-Web, and gRPC on one port; cleartext HTTP/2 (h2c) lets gRPC
// clients connect without TLS.
type Module struct {
	config.Base[Config]

	config Config

	handler   http.Handler
	tlsConfig *tls.Config
	server    *http.Server
	addrPort  netip.AddrPort

	mu       sync.Mutex
	listener net.Listener
}

// NewModule creates a new Connect-RPC server module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "connect", m.config.Name, &m.config)

	return m
}

// Constructors returns the WithService, WithHandler and WithSlot constructors,
// whose parameters the runtime resolves before Init.
func (m *Module) Constructors() []lakta.Constructor {
	constructors := slices.Clone(m.config.serviceConstructors)
	for _, path := range slices.Sorted(maps.Keys(m.config.handlerConstructors)) {
		constructors = append(constructors, m.config.handlerConstructors[path])
	}

	return append(constructors, m.config.Slots.Constructors()...)
}

// Init builds the interceptor slots, mounts WithHandler entries as-is, passes
// the shared []connect.HandlerOption into each WithService registrar, runs the
// mounted-service hooks and wraps the mux in the limits and HTTP middlewares.
func (m *Module) Init(ctx context.Context, profile lakta.Optional[config.Profile]) error {
	mux := http.NewServeMux()

	chain, err := m.config.chain(ctx)
	if err != nil {
		return oops.Wrapf(err, "failed to build interceptors")
	}

	handlers := make(map[string]http.Handler, len(m.config.Handlers)+len(m.config.handlerConstructors))
	maps.Copy(handlers, m.config.Handlers)
	for path, constructor := range m.config.handlerConstructors {
		h, err := construct[http.Handler](ctx, constructor)
		if err != nil {
			return oops.With("path", path).Wrapf(err, "failed to construct handler")
		}
		handlers[path] = h
	}

	registrars := slices.Clone(m.config.ServiceRegistrars)
	for _, constructor := range m.config.serviceConstructors {
		reg, err := construct[ServiceRegistrar](ctx, constructor)
		if err != nil {
			return oops.Wrapf(err, "failed to construct service")
		}
		registrars = append(registrars, reg)
	}

	paths := make([]string, 0, len(handlers)+len(registrars))
	for path, h := range handlers {
		mux.Handle(path, h)
		paths = append(paths, path)
	}

	var unchained []string
	chained := make(map[string]bool, len(registrars))
	for _, reg := range registrars {
		applied := false
		probed := append([]connect.Interceptor{appliedProbe{applied: &applied}}, chain...)

		path, h := reg(ctx, m.config.handlerOptions(probed))
		mux.Handle(path, h)
		paths = append(paths, path)
		if applied {
			chained[path] = true
		} else {
			unchained = append(unchained, path)
		}
	}

	mounted, unresolved := resolveMounted(paths, chained)
	unchained = withoutEmptyServices(unchained, mounted)
	if m.config.chainRequired {
		if err := m.checkChained(slices.Sorted(maps.Keys(handlers)), unresolved, unchained); err != nil {
			return err
		}
	}
	for _, hook := range m.config.MountedHooks {
		if err := hook(ctx, mounted); err != nil {
			return oops.Wrapf(err, "mounted-service hook failed")
		}
	}

	handler := m.config.limitsMiddleware(procedures(mounted), mux)
	for _, mw := range slices.Backward(m.config.HTTPMiddlewares) {
		handler = mw(handler)
	}
	handler = m.config.peerMiddleware(handler)

	if err := m.checkProduction(profile); err != nil {
		return err
	}

	if m.config.TLSProvider != nil {
		tlsConfig, terr := m.config.TLSProvider(ctx)
		if terr != nil {
			return oops.Wrapf(terr, "failed to build server TLS config")
		}
		m.tlsConfig = tlsConfig
	}

	addrPort, err := m.config.AddrPort()
	if err != nil {
		return oops.Wrapf(err, "failed to parse host address")
	}
	m.addrPort = addrPort
	m.handler = handler

	return nil
}

// withoutEmptyServices drops paths of services that declare no RPCs: the probe
// only fires when a handler for an RPC is built, so such a service looks
// unchained although it has nothing the slots could protect.
func withoutEmptyServices(unchained []string, mounted []MountedService) []string {
	return slices.DeleteFunc(unchained, func(path string) bool {
		return slices.ContainsFunc(mounted, func(s MountedService) bool {
			return s.Path == path && s.Descriptor.Methods().Len() == 0
		})
	})
}

// checkChained fails for anything mounted outside the slot chain that was not
// declared so with WithUnprotectedHandler.
func (m *Module) checkChained(handlers, unresolved, unchained []string) error {
	for _, path := range handlers {
		if !m.config.unprotected[path] {
			return oops.With("path", path).Errorf(
				"handler %s is mounted outside the required interceptor slots: use WithUnprotectedHandler if that is intended", path)
		}
	}
	for _, path := range unresolved {
		if !m.config.unprotected[path] {
			return oops.With("path", path).Errorf("mounted path %s is not a protobuf service, so the required interceptor slots never see it", path)
		}
	}
	if len(unchained) > 0 {
		return oops.With("path", unchained[0]).Errorf(
			"service %s was built without the handler options its registrar received, so the required interceptor slots never run for it", unchained[0])
	}

	return nil
}

// construct calls a WithHandler/WithService constructor and returns its first
// result as T.
func construct[T any](ctx context.Context, constructor lakta.Constructor) (T, error) { //nolint:ireturn
	var result T

	values, err := constructor.Call(ctx)
	if err != nil {
		return result, oops.Wrap(err)
	}

	want := reflect.TypeFor[T]()
	if len(values) == 0 || values[0] == nil || !reflect.TypeOf(values[0]).ConvertibleTo(want) {
		got := "nothing"
		if len(values) > 0 {
			got = fmt.Sprintf("%T", values[0])
		}
		return result, oops.
			With("constructor", constructor.Name()).
			Errorf("constructor %s returns %s, want %v as its first result", constructor.Name(), got, want)
	}

	result, _ = reflect.ValueOf(values[0]).Convert(want).Interface().(T)

	return result, nil
}

// Start listens and serves; races Serve against ctx.Done() (copied from grpc/server).
// When H2C is set and TLS is not, the server advertises cleartext HTTP/2 so gRPC
// clients connect without TLS (stdlib replacement for the deprecated x/net/h2c).
func (m *Module) Start(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.addrPort.String())
	if err != nil {
		return oops.Wrapf(err, "failed to listen on %s", m.addrPort)
	}

	tlsConfig := m.tlsConfig
	if tlsConfig == nil {
		tlsConfig, err = m.config.ServerTLSConfig()
		if err != nil {
			return oops.Wrapf(err, "failed to build server TLS config")
		}
	}

	// Handlers see the runtime ctx values (injector, logger) but not its
	// cancellation, which would abort in-flight requests before the drain.
	baseCtx := context.WithoutCancel(ctx)
	server := m.config.HTTPServer()
	server.Handler = m.handler
	server.TLSConfig = tlsConfig
	server.BaseContext = func(net.Listener) context.Context { return baseCtx }
	server.ErrorLog = newHandshakeLogger(baseCtx)
	if m.config.H2C && tlsConfig == nil {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
		server.Protocols = protocols
	}

	m.mu.Lock()
	m.listener = listener
	m.server = server
	m.mu.Unlock()

	slox.Info(ctx, "connect server started", slog.String("address", m.addrPort.String()))

	var wg errgroup.Group
	wg.Go(func() error {
		var serveErr error
		if tlsConfig != nil {
			serveErr = server.ServeTLS(listener, "", "")
		} else {
			serveErr = server.Serve(listener)
		}
		if stderrors.Is(serveErr, http.ErrServerClosed) {
			return nil
		}
		return oops.Wrapf(serveErr, "failed to serve connect server")
	})

	startDone := make(chan error, 1)
	go func() {
		startDone <- wg.Wait()
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-startDone:
		return err
	}
}

// Shutdown drains in-flight requests via http.Server.Shutdown raced against the
// runtime's 30s deadline (net/http analogue of grpc GracefulStop).
func (m *Module) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	srv := m.server
	m.mu.Unlock()

	if srv == nil {
		return nil
	}

	return oops.Wrapf(srv.Shutdown(ctx), "failed to shut down connect server")
}

// checkProduction enforces RequirePeerAuth under a production profile: mTLS
// must be configured and the caller allow-list must not be empty.
func (m *Module) checkProduction(provided lakta.Optional[config.Profile]) error {
	if !m.config.RequirePeerAuth {
		return nil
	}
	profile := config.Profile(os.Getenv("LAKTA_PROFILE"))
	if p, ok := provided.Get(); ok {
		profile = p
	}
	if !profile.IsProduction() {
		return nil
	}
	if m.config.TLSProvider == nil && !m.config.TLS.Enabled() {
		return oops.Errorf("connect: mTLS is required under production profile %q", profile)
	}
	if len(m.config.AllowedCallers) == 0 {
		return oops.Errorf("connect: allowed_callers must not be empty under production profile %q", profile)
	}
	return nil
}

// Addr returns the listener's network address, or nil before Start (tests bind port: 0).
func (m *Module) Addr() net.Addr {
	m.mu.Lock()
	listener := m.listener
	m.mu.Unlock()

	if listener == nil {
		return nil
	}
	return listener.Addr()
}
