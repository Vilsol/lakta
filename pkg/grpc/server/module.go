package grpcserver

import (
	"context"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// Module manages a gRPC server lifecycle.
type Module struct {
	config.Base[Config]
	lakta.SyncCtx

	config Config

	server   *grpc.Server
	addrPort netip.AddrPort
	health   *health.Health

	mu          sync.Mutex
	listener    net.Listener
	serveCtx    context.Context //nolint:containedctx // cancelled on shutdown deadline to drain in-flight handlers
	cancelServe context.CancelFunc
}

// serveContext lazily derives a cancellable child of the runtime context the
// first time a handler runs. Cancelling it on the shutdown deadline unblocks
// in-flight handlers so the single GracefulStop drains: gRPC offers no safe
// hard Stop() while GracefulStop is in progress (grpc/grpc-go#8480).
func (m *Module) serveContext() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.serveCtx == nil {
		m.serveCtx, m.cancelServe = context.WithCancel(m.RuntimeCtx())
	}

	return m.serveCtx
}

// NewModule creates a new gRPC server module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryGRPC, "server", m.config.Name, &m.config)

	return m
}

// Constructors returns the service, slot and tap handle constructors, whose
// parameters the runtime resolves before Init.
func (m *Module) Constructors() []lakta.Constructor {
	// Sorted because map order is random and module metadata must be stable across runs.
	constructors := slices.SortedFunc(maps.Values(m.config.serviceConstructors), func(a, b lakta.Constructor) int {
		return strings.Compare(a.Name(), b.Name())
	})
	constructors = append(constructors, m.config.Slots.Constructors()...)

	return append(constructors, m.config.TapHandles...)
}

// Init creates the gRPC server and builds its slot pipeline. The health
// registry, when one is provided, answers the gRPC health check.
func (m *Module) Init(ctx context.Context, h lakta.Optional[*health.Health]) error {
	m.health, _ = h.Get()

	// Not a slot: every slot and handler relies on it. The request context
	// keeps its metadata, deadline, peer and cancellation; joining adds the
	// injector and logger, and serveCtx's shutdown cancellation.
	//
	// It is also the last line of defence against a panic: SlotRecovery sits
	// inside the outer slots and can be replaced, and grpc-go does not
	// recover, so a panic that escapes it would take the whole process down.
	contextInjector := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (_ any, err error) {
		ctx, release := lakta.JoinContext(m.serveContext(), ctx)
		defer release()
		defer func() {
			if p := recover(); p != nil {
				err = panicStatus(ctx, p)
			}
		}()

		return handler(ctx, req)
	}

	streamContextInjector := func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		ctx, release := lakta.JoinContext(m.serveContext(), ss.Context())
		defer release()
		defer func() {
			if p := recover(); p != nil {
				err = panicStatus(ctx, p)
			}
		}()

		return handler(srv, &contextServerStream{ServerStream: ss, ctx: ctx})
	}

	creds, err := m.config.ServerCredentials()
	if err != nil {
		return oops.Wrapf(err, "failed to resolve server credentials")
	}

	built, err := m.config.buildPipeline(ctx)
	if err != nil {
		return err
	}

	tapHandle, err := m.config.tapHandle(ctx)
	if err != nil {
		return err
	}

	serverOptions := []grpc.ServerOption{
		grpc.KeepaliveParams(m.config.KeepaliveServerParameters()),
		grpc.KeepaliveEnforcementPolicy(m.config.KeepaliveEnforcementPolicy()),
		grpc.ChainUnaryInterceptor(append([]grpc.UnaryServerInterceptor{contextInjector}, built.unary...)...),
		grpc.ChainStreamInterceptor(append([]grpc.StreamServerInterceptor{streamContextInjector}, built.stream...)...),
	}

	for _, handler := range built.stats {
		serverOptions = append(serverOptions, grpc.StatsHandler(handler))
	}

	if tapHandle != nil {
		serverOptions = append(serverOptions, grpc.InTapHandle(tapHandle))
	}

	if creds != nil {
		serverOptions = append(serverOptions, grpc.Creds(creds))
	}

	serverOptions = append(serverOptions, m.config.ServerOptions...)

	server := grpc.NewServer(serverOptions...)

	for descriptor, service := range m.config.Services {
		server.RegisterService(descriptor, service)
	}

	for descriptor, constructor := range m.config.serviceConstructors {
		service, err := constructService(ctx, descriptor, constructor)
		if err != nil {
			return err
		}
		server.RegisterService(descriptor, service)
	}

	m.server = server

	addrPort, err := m.config.AddrPort()
	if err != nil {
		return oops.Wrapf(err, "failed to parse host address")
	}
	m.addrPort = addrPort

	mounted := m.config.mounted()
	for _, hook := range m.config.MountedHooks {
		if err := hook(ctx, mounted); err != nil {
			return oops.Wrapf(err, "mounted-service hook failed")
		}
	}

	return nil
}

// Start begins listening and serving gRPC requests.
func (m *Module) Start(ctx context.Context) error {
	if m.config.HealthCheck {
		healthpb.RegisterHealthServer(m.server, newHealthServer(m.health))
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.addrPort.String())
	if err != nil {
		return oops.Wrapf(err, "failed to listen on %s", m.addrPort)
	}

	m.mu.Lock()
	m.listener = listener
	m.mu.Unlock()

	slox.Info(ctx, "gRPC server started", slog.String("address", m.addrPort.String()))

	var wg errgroup.Group
	wg.Go(func() error {
		return oops.Wrapf(m.server.Serve(listener), "failed to serve gRPC server")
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

// constructService builds a service from DI and checks it against the
// descriptor here, because grpc.Server.RegisterService exits the process on a
// mismatch instead of returning an error.
func constructService(ctx context.Context, descriptor *grpc.ServiceDesc, constructor lakta.Constructor) (any, error) {
	values, err := constructor.Call(ctx)
	if err != nil {
		return nil, oops.With("service", descriptor.ServiceName).Wrapf(err, "failed to construct grpc service")
	}

	if len(values) == 0 {
		return nil, oops.With("service", descriptor.ServiceName).Errorf("constructor %s returns no service", constructor.Name())
	}

	handlerType := reflect.TypeOf(descriptor.HandlerType).Elem()
	if serviceType := reflect.TypeOf(values[0]); serviceType == nil || !serviceType.Implements(handlerType) {
		return nil, oops.
			With("service", descriptor.ServiceName).
			Errorf("constructor %s returns %v, which does not implement %v", constructor.Name(), serviceType, handlerType)
	}

	return values[0], nil
}

// Shutdown gracefully stops the gRPC server. If the context deadline is
// exceeded before in-flight RPCs drain, it cancels their handler contexts so
// they return and GracefulStop completes. It deliberately never calls Stop()
// concurrently with GracefulStop: gRPC funnels both into one internal routine
// guarded by a shared mutex, and calling them together deadlocks
// (grpc/grpc-go#8480, grpc/grpc-go#4584).
func (m *Module) Shutdown(ctx context.Context) error {
	if m.server == nil {
		return nil
	}

	stopped := make(chan struct{})
	go func() {
		m.server.GracefulStop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-ctx.Done():
		m.mu.Lock()
		cancel := m.cancelServe
		m.mu.Unlock()

		if cancel != nil {
			cancel()
		}

		<-stopped
	}

	return nil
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

type contextServerStream struct {
	grpc.ServerStream

	ctx context.Context //nolint:containedctx
}

func (s *contextServerStream) Context() context.Context {
	return s.ctx
}

// panicStatus turns a panic that escaped the recovery slot into an Internal
// status, keeping the panic value in the log and off the wire.
func panicStatus(ctx context.Context, p any) error {
	slox.Error(ctx, "recovered from panic outside the recovery slot",
		slog.Any("panic", p), slog.String("stack", string(debug.Stack())))

	return status.Error(codes.Internal, "internal error") //nolint:wrapcheck // status error is the translation, not a wrapped cause
}
