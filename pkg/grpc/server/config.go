package grpcserver

import (
	"errors"
	"net/netip"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/tap"
)

const (
	defaultPort = 50051

	defaultMaxConnectionIdle  = 5 * time.Minute
	defaultKeepaliveTime      = 2 * time.Hour
	defaultKeepaliveTimeout   = 20 * time.Second
	defaultEnforcementMinTime = 30 * time.Second

	// grpc-go raises a shorter server ping interval to this.
	minKeepaliveTime = time.Second
)

// Config represents configuration for GRPC server [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Host specifies the address for the GRPC server to bind to.
	Host string `koanf:"host"`

	// Port represents the port number on which the GRPC server listens.
	Port uint16 `koanf:"port"`

	// HealthCheck determines whether gRPC health checking is enabled or disabled.
	HealthCheck bool `koanf:"health_check"`

	// DefaultDeadline is applied to unary calls whose client sent none. Zero
	// leaves them without a deadline.
	DefaultDeadline time.Duration `koanf:"default_deadline"`

	// MaxDeadline caps unary client deadlines. Zero means no cap.
	MaxDeadline time.Duration `koanf:"max_deadline"`

	// Keepalive configures HTTP/2 keepalive pings and idle-connection handling.
	Keepalive Keepalive `koanf:"keepalive"`

	// TLS configures file-path based transport security. When unset the server
	// listens in plaintext.
	TLS config.TLS `koanf:"tls"`

	// Services is a map of gRPC service descriptors and their implementations to be registered on the server.
	Services map[*grpc.ServiceDesc]any `code_only:"WithService" koanf:"-"`

	// serviceConstructors are services built from DI at Init, set by passing a
	// constructor function to WithService.
	serviceConstructors map[*grpc.ServiceDesc]lakta.Constructor

	// Credentials overrides TLS with explicit transport credentials, e.g. a
	// SPIFFE/SPIRE source via credentials.NewTLS(tlsconfig.MTLSServerConfig(...)).
	// Takes precedence over TLS when set.
	Credentials credentials.TransportCredentials `code_only:"WithCredentials" koanf:"-"`

	// Slots is the interceptor pipeline: the built-in defaults plus whatever
	// WithSlot, ReplaceSlot, WithUnaryInterceptor and WithStreamInterceptor put
	// there (code-only).
	Slots lakta.Slots `code_only:"WithSlot" koanf:"-"`

	// TapHandles run before a request's message is read, in registration order
	// (code-only).
	TapHandles []lakta.Constructor `code_only:"WithTapHandle" koanf:"-"`

	// ServerOptions are passed to grpc.NewServer after the module's own (code-only).
	ServerOptions []grpc.ServerOption `code_only:"WithServerOptions" koanf:"-"`

	// MountedHooks receive the served services at the end of Init (code-only).
	MountedHooks []MountedHook `code_only:"WithMountedHook" koanf:"-"`

	// requiredSlots repeats what Slots.Require was given: Slots only checks that
	// a slot is filled, the module also checks that both RPC kinds are covered.
	requiredSlots []Slot
}

// Keepalive holds the server's keepalive parameters and the policy it
// enforces on client pings.
type Keepalive struct {
	// MaxConnectionIdle closes a connection that has had no RPC in flight for
	// this long. Zero never closes idle connections.
	MaxConnectionIdle time.Duration `koanf:"max_connection_idle"`

	// Time is how long a connection may see no activity before the server
	// pings the client.
	Time time.Duration `koanf:"time"`

	// Timeout is how long the server waits for a ping to be acknowledged
	// before closing the connection.
	Timeout time.Duration `koanf:"timeout"`

	// MinTime is the shortest interval a client may ping at; a client pinging
	// more often is disconnected.
	MinTime time.Duration `koanf:"min_time"`

	// PermitWithoutStream lets clients ping while no RPC is in flight.
	PermitWithoutStream bool `koanf:"permit_without_stream"`
}

// Validate rejects the values grpc-go would replace with its own defaults.
func (k Keepalive) Validate() error {
	var problems []error

	if k.MaxConnectionIdle < 0 {
		problems = append(problems, oops.Errorf("max_connection_idle must not be negative, got %s", k.MaxConnectionIdle))
	}
	if k.Time < minKeepaliveTime {
		problems = append(problems, oops.Errorf("time must be at least %s, got %s", minKeepaliveTime, k.Time))
	}
	if k.Timeout <= 0 {
		problems = append(problems, oops.Errorf("timeout must be positive, got %s", k.Timeout))
	}
	if k.MinTime <= 0 {
		problems = append(problems, oops.Errorf("min_time must be positive, got %s", k.MinTime))
	}

	return errors.Join(problems...)
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name: config.DefaultInstanceName,
		Host: "0.0.0.0",
		Port: defaultPort,
		Keepalive: Keepalive{
			MaxConnectionIdle:   defaultMaxConnectionIdle,
			Time:                defaultKeepaliveTime,
			Timeout:             defaultKeepaliveTimeout,
			MinTime:             defaultEnforcementMinTime,
			PermitWithoutStream: true,
		},
		Services: make(map[*grpc.ServiceDesc]any),
		Slots:    defaultSlots(),

		serviceConstructors: make(map[*grpc.ServiceDesc]lakta.Constructor),
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// AddrPort returns the parsed address and port for the server.
func (c *Config) AddrPort() (netip.AddrPort, error) {
	addr, err := netip.ParseAddr(c.Host)
	if err != nil {
		return netip.AddrPort{}, oops.Wrapf(err, "failed to parse host address")
	}
	return netip.AddrPortFrom(addr, c.Port), nil
}

// Validate checks the listen address.
func (c *Config) Validate() error {
	_, err := c.AddrPort()
	return err
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithService adds service to the list of services to be registered (code-only).
// service is either the implementation itself or a constructor function whose
// parameters are resolved from DI and whose first result is the implementation.
func WithService(serviceDescriptor *grpc.ServiceDesc, service any) Option {
	return func(m *Config) {
		if reflect.TypeOf(service).Kind() == reflect.Func {
			m.serviceConstructors[serviceDescriptor] = lakta.NewConstructor(service)
			return
		}
		m.Services[serviceDescriptor] = service
	}
}

// WithCredentials sets explicit transport credentials, overriding TLS file
// config. Use for in-process sources such as SPIFFE/SPIRE (code-only).
func WithCredentials(creds credentials.TransportCredentials) Option {
	return func(m *Config) { m.Credentials = creds }
}

// WithUnaryInterceptor appends a unary interceptor to SlotUser, the innermost
// slot (code-only): shorthand for dropping in a third-party interceptor.
// interceptor is either a grpc.UnaryServerInterceptor or a constructor
// returning one, whose parameters are resolved from DI. Streaming RPCs do not
// pass through it; a concern that must cover both kinds belongs in WithSlot.
func WithUnaryInterceptor(interceptor any) Option {
	constructor := lakta.ConstructorFor[grpc.UnaryServerInterceptor]("grpcserver.WithUnaryInterceptor", interceptor)
	return func(m *Config) { m.Slots.Append(SlotUser, constructor) }
}

// WithStreamInterceptor appends a stream interceptor to SlotUser (code-only).
// Like WithUnaryInterceptor it also accepts a constructor.
func WithStreamInterceptor(interceptor any) Option {
	constructor := lakta.ConstructorFor[grpc.StreamServerInterceptor]("grpcserver.WithStreamInterceptor", interceptor)
	return func(m *Config) { m.Slots.Append(SlotUser, constructor) }
}

// WithTapHandle adds a tap handle (code-only): it sees every request before
// its message is read, which makes it the cheapest place to shed load. handle
// is either a tap.ServerInHandle or a constructor returning one, whose
// parameters are resolved from DI:
//
//	grpcserver.WithTapHandle(resgrpc.NewServerInHandle("api"))
//
// Several handles run in the order given. A tap handle runs outside the slot
// pipeline: its rejection is not logged or rendered by any slot, so it must
// return a gRPC status error. grpc-go accepts one tap handle per server, so do
// not also pass grpc.InTapHandle to WithServerOptions.
func WithTapHandle(handle any) Option {
	constructor := lakta.ConstructorFor[tap.ServerInHandle]("grpcserver.WithTapHandle", handle)
	return func(m *Config) { m.TapHandles = append(m.TapHandles, constructor) }
}

// WithServerOptions passes options straight to grpc.NewServer, after the
// module's own (code-only). It is the escape hatch for what the module does
// not model, such as message size limits. Interceptors belong in slots: one
// installed here with grpc.UnaryInterceptor runs before the request context
// is joined with the runtime's.
func WithServerOptions(opts ...grpc.ServerOption) Option {
	return func(m *Config) { m.ServerOptions = append(m.ServerOptions, opts...) }
}

// ServerCredentials resolves the transport credentials for the server:
// explicit Credentials win, otherwise TLS file paths are loaded, otherwise nil
// (plaintext).
func (c *Config) ServerCredentials() (credentials.TransportCredentials, error) { //nolint:ireturn
	if c.Credentials != nil {
		return c.Credentials, nil
	}

	tlsCfg, err := c.TLS.ServerConfig()
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build server TLS config")
	}
	if tlsCfg == nil {
		return nil, nil
	}

	return credentials.NewTLS(tlsCfg), nil
}

// KeepaliveServerParameters returns the server's keepalive parameters.
func (c *Config) KeepaliveServerParameters() keepalive.ServerParameters {
	return keepalive.ServerParameters{
		MaxConnectionIdle: c.Keepalive.MaxConnectionIdle,
		Time:              c.Keepalive.Time,
		Timeout:           c.Keepalive.Timeout,
	}
}

// KeepaliveEnforcementPolicy returns the server's keepalive enforcement policy.
func (c *Config) KeepaliveEnforcementPolicy() keepalive.EnforcementPolicy {
	return keepalive.EnforcementPolicy{
		MinTime:             c.Keepalive.MinTime,
		PermitWithoutStream: c.Keepalive.PermitWithoutStream,
	}
}
