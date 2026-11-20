package connect

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/netip"
	"reflect"
	"time"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

const (
	defaultPort              = 8080
	defaultReadHeaderTimeout = 10 * time.Second
)

// ServiceRegistrar defers handler construction until Init, when the injector is
// in ctx — mirrors grpcclient.ClientRegistrar. It receives the assembled shared
// []connect.HandlerOption (interceptor slots and read limit) and returns a connect constructor's
// (path, handler) pair; connect already yields the concrete types, so no generic
// is needed (unlike WithClient[T]).
type ServiceRegistrar func(ctx context.Context, opts []connect.HandlerOption) (string, http.Handler)

// Config represents configuration for the Connect-RPC server [Module]. One
// net/http+h2c handler serves Connect, gRPC-Web, and gRPC on a single port.
type Config struct {
	// Name is the instance name.
	Name string `koanf:"-"`

	// Host specifies the address for the server to bind to.
	Host string `koanf:"host" native:"Addr"`

	// Port represents the port number on which the server listens.
	Port uint16 `koanf:"port"`

	// H2C enables cleartext HTTP/2 (h2c) so gRPC clients work without TLS. When
	// TLS is set, standard HTTP/2-over-TLS is used and H2C is ignored.
	H2C bool `koanf:"h2c"`

	// ReadTimeout bounds reading the entire request incl. body for unary
	// procedures only (a per-request read deadline). Zero means no limit.
	// Streams are never bounded by it.
	ReadTimeout time.Duration `koanf:"read_timeout" native:"ReadTimeout"`

	// ReadMaxBytes caps each request message (connect ResourceExhausted beyond
	// it) and the whole body of unary procedures. Zero means no cap.
	ReadMaxBytes int `koanf:"read_max_bytes"`

	// MaxHeaderBytes caps request header size (http.Server.MaxHeaderBytes).
	MaxHeaderBytes int `koanf:"max_header_bytes" native:"MaxHeaderBytes"`

	// DefaultDeadline is applied to unary calls whose client sent none. Zero
	// leaves them without a deadline.
	DefaultDeadline time.Duration `koanf:"default_deadline"`

	// MaxDeadline caps unary client deadlines. Zero means no cap.
	MaxDeadline time.Duration `koanf:"max_deadline"`

	// AllowGet permits Connect GET requests (side-effect-free RPCs); otherwise
	// GET is refused with 405.
	AllowGet bool `koanf:"allow_get"`

	// AllowedCallers lists the SPIFFE IDs allowed to call this server when peer
	// auth is active (TLSProvider set or RequirePeerAuth). Empty denies everyone.
	AllowedCallers []string `koanf:"allowed_callers"`

	// TrustedIPCallers lists the SPIFFE IDs whose X-Client-IP header is believed.
	TrustedIPCallers []string `koanf:"trusted_ip_callers"`

	// RequirePeerAuth makes mTLS and a non-empty AllowedCallers mandatory under
	// a production profile (anything but dev/test), failing Init otherwise.
	RequirePeerAuth bool `koanf:"require_peer_auth"`

	// TLSProvider builds the server *tls.Config during Init (e.g. SPIFFE SVIDs).
	// It takes precedence over TLS and disables h2c.
	TLSProvider func(ctx context.Context) (*tls.Config, error) `code_only:"WithTLSProvider" koanf:"-"`

	// ReadHeaderTimeout bounds reading request headers (maps to
	// http.Server.ReadHeaderTimeout), as a slowloris guard. Zero means no limit.
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" native:"ReadHeaderTimeout"`

	// TLS configures file-path based transport security. When unset the server
	// listens in plaintext (h2c if H2C is true).
	TLS config.TLS `koanf:"tls" native:"TLSConfig"`

	// Native sets the net/http Server fields this Config has no key of its own
	// for, by the snake_case name of the field. A key left unset keeps
	// net/http's default.
	Native config.Native[http.Server] `koanf:"native"`

	// Handlers holds directly-registered (path, handler) pairs from WithHandler
	// and WithUnprotectedHandler.
	Handlers map[string]http.Handler `code_only:"WithHandler" koanf:"-"`

	// ServiceRegistrars holds deferred DI-resolved registrars from WithService.
	ServiceRegistrars []ServiceRegistrar `code_only:"WithService" koanf:"-"`

	// handlerConstructors and serviceConstructors are built from DI at Init,
	// set by passing a constructor function to WithHandler or WithService.
	handlerConstructors map[string]lakta.Constructor
	serviceConstructors []lakta.Constructor

	// unprotected holds the handler paths mounted with WithUnprotectedHandler.
	unprotected map[string]bool

	// Slots is the interceptor chain (see Slot): the built-ins plus what
	// WithSlot and ReplaceSlot put there; each constructor is built from DI at Init.
	Slots lakta.Slots `code_only:"WithSlot" koanf:"-"`

	// chainRequired is set by WithRequiredSlots: nothing may then be mounted
	// outside the slot chain unacknowledged.
	chainRequired bool

	// HTTPMiddlewares wrap the whole handler, first registered outermost. They
	// run before connect reads the request body.
	HTTPMiddlewares []func(http.Handler) http.Handler `code_only:"WithHTTPMiddleware" koanf:"-"`

	// MountedHooks receive the mounted services at the end of Init.
	MountedHooks []MountedHook `code_only:"WithMountedHook" koanf:"-"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:              config.DefaultInstanceName,
		Host:              "0.0.0.0",
		Port:              defaultPort,
		H2C:               true,
		MaxHeaderBytes:    http.DefaultMaxHeaderBytes,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		Handlers:          make(map[string]http.Handler),
		Slots:             defaultSlots(),

		handlerConstructors: make(map[string]lakta.Constructor),
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// HTTPServer returns the http.Server the configuration describes: the native
// block and this Config's own keys. The module adds the handler, TLS and the
// request context.
func (c *Config) HTTPServer() *http.Server {
	server := &http.Server{ReadHeaderTimeout: c.ReadHeaderTimeout, MaxHeaderBytes: c.MaxHeaderBytes}
	c.Native.Apply(server)

	return server
}

// AddrPort returns the parsed address and port for the server (copied from grpc/server).
func (c *Config) AddrPort() (netip.AddrPort, error) {
	addr, err := netip.ParseAddr(c.Host)
	if err != nil {
		return netip.AddrPort{}, oops.Wrapf(err, "failed to parse host address")
	}
	return netip.AddrPortFrom(addr, c.Port), nil
}

// Validate checks the listen address and the header limit net/http would
// otherwise replace with its own default.
func (c *Config) Validate() error {
	var problems []error

	if _, err := c.AddrPort(); err != nil {
		problems = append(problems, err)
	}

	if c.MaxHeaderBytes <= 0 {
		problems = append(problems, oops.Errorf("max_header_bytes must be positive, got %d", c.MaxHeaderBytes))
	}

	return errors.Join(problems...)
}

// ServerTLSConfig builds the *tls.Config for HTTP/2-over-TLS, or nil (plaintext/h2c).
func (c *Config) ServerTLSConfig() (*tls.Config, error) {
	cfg, err := c.TLS.ServerConfig()
	return cfg, oops.Wrapf(err, "failed to build server TLS config")
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithHandler registers a pre-built (path, handler) pair directly; spreads a
// connect constructor's return: connect.WithHandler(greetv1connect.NewGreetServiceHandler(svc)).
// handler is either an http.Handler or a constructor function whose parameters
// are resolved from DI at Init and whose first result is the http.Handler.
// CAVEAT: the shared interceptor chain is NOT injected here — the handler is
// registered as-is, so the caller owns any options it was built with. Prefer
// WithService (which receives the assembled chain) unless the handler is already
// fully configured. Because nothing says the handler is meant to be outside the
// chain, WithRequiredSlots refuses it; WithUnprotectedHandler mounts the same
// way and says so.
func WithHandler(path string, handler any) Option {
	if h, ok := handler.(http.Handler); ok {
		return func(m *Config) {
			if m.Handlers == nil {
				m.Handlers = make(map[string]http.Handler)
			}
			delete(m.handlerConstructors, path)
			delete(m.unprotected, path)
			m.Handlers[path] = h
		}
	}

	constructor := lakta.NewConstructor(handler)

	return func(m *Config) {
		if m.handlerConstructors == nil {
			m.handlerConstructors = make(map[string]lakta.Constructor)
		}
		delete(m.Handlers, path)
		delete(m.unprotected, path)
		m.handlerConstructors[path] = constructor
	}
}

// WithUnprotectedHandler mounts handler (a value or a constructor, as for
// WithHandler) and declares that it is meant to sit outside the interceptor
// chain: no authentication, authorization, limits or error rendering apply to
// it. It is the way to serve a non-RPC endpoint (a webhook, a static file)
// next to WithRequiredSlots, which refuses a plain WithHandler.
func WithUnprotectedHandler(path string, handler any) Option {
	mount := WithHandler(path, handler)

	return func(m *Config) {
		mount(m)
		if m.unprotected == nil {
			m.unprotected = make(map[string]bool)
		}
		m.unprotected[path] = true
	}
}

// WithService is the recommended registrar: it defers handler construction to Init
// and RECEIVES the assembled shared []connect.HandlerOption (interceptor chain)
// to pass into the connect constructor. Not generic — connect constructors
// already return the concrete (path, handler) pair.
//
// service is either a ServiceRegistrar or a constructor function whose
// parameters are resolved from DI at Init and whose first result is the
// ServiceRegistrar, so the implementation receives its dependencies by type:
//
//	connect.WithService(func(svc *GreetServer) connect.ServiceRegistrar {
//		return func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
//			return greetv1connect.NewGreetServiceHandler(svc, opts...)
//		}
//	})
func WithService(service any) Option {
	registrarType := reflect.TypeFor[ServiceRegistrar]()
	if v := reflect.ValueOf(service); v.IsValid() && v.Type().ConvertibleTo(registrarType) {
		registrar, _ := v.Convert(registrarType).Interface().(ServiceRegistrar)
		return func(m *Config) { m.ServiceRegistrars = append(m.ServiceRegistrars, registrar) }
	}

	constructor := lakta.NewConstructor(service)

	return func(m *Config) { m.serviceConstructors = append(m.serviceConstructors, constructor) }
}

// WithTLSProvider builds the server TLS config during Init.
func WithTLSProvider(fn func(ctx context.Context) (*tls.Config, error)) Option {
	return func(m *Config) { m.TLSProvider = fn }
}

// WithHTTPMiddleware wraps the whole server handler, outside the RPC
// interceptor chain and around every mounted path; the first registered runs
// outermost. It is the place for middleware that is not about RPCs (CORS,
// compression); anything per-RPC belongs in a slot.
func WithHTTPMiddleware(mw func(http.Handler) http.Handler) Option {
	return func(m *Config) { m.HTTPMiddlewares = append(m.HTTPMiddlewares, mw) }
}
