package grpcserver

import (
	"fmt"
	"net/netip"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
)

const (
	defaultHost = "0.0.0.0"
	defaultPort = 50051

	defaultMaxConnectionIdle  = 5 * time.Minute
	defaultKeepaliveTime      = 2 * time.Hour
	defaultKeepaliveTimeout   = 20 * time.Second
	defaultEnforcementMinTime = 30 * time.Second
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

	// UnaryInterceptors are appended after the built-in
	// contextInjector/logging/recovery trio, in registration order (code-only).
	UnaryInterceptors []lakta.Constructor `code_only:"WithUnaryInterceptor" koanf:"-"`

	// StreamInterceptors are appended after the built-in trio, in registration
	// order (code-only).
	StreamInterceptors []lakta.Constructor `code_only:"WithStreamInterceptor" koanf:"-"`
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:     config.DefaultInstanceName,
		Host:     defaultHost,
		Port:     defaultPort,
		Services: make(map[*grpc.ServiceDesc]any),

		serviceConstructors: make(map[*grpc.ServiceDesc]lakta.Constructor),
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// LoadFromKoanf loads configuration from koanf instance at the given path.
func (c *Config) LoadFromKoanf(k *koanf.Koanf, path string) error {
	return oops.Wrapf(config.UnmarshalKoanf(c, k, path), "failed to unmarshal config")
}

// AddrPort returns the parsed address and port for the server.
func (c *Config) AddrPort() (netip.AddrPort, error) {
	addr, err := netip.ParseAddr(c.Host)
	if err != nil {
		return netip.AddrPort{}, oops.Wrapf(err, "failed to parse host address")
	}
	return netip.AddrPortFrom(addr, c.Port), nil
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithHost sets the host address.
func WithHost(host string) Option {
	return func(m *Config) { m.Host = host }
}

// WithPort sets the port number.
func WithPort(port uint16) Option {
	return func(m *Config) { m.Port = port }
}

// WithHealthCheck enables or disables the gRPC health check.
func WithHealthCheck(enabled bool) Option {
	return func(m *Config) { m.HealthCheck = enabled }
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

// WithUnaryInterceptor appends a unary interceptor, applied after the built-in
// contextInjector/logging/recovery trio (code-only). interceptor is either a
// grpc.UnaryServerInterceptor or a constructor returning one, whose parameters
// are resolved from DI:
//
//	grpcserver.WithUnaryInterceptor(func(reg *verifier.Registry) (grpc.UnaryServerInterceptor, error) {
//		return authgrpc.NewUnaryServerInterceptor(reg, "default")
//	})
func WithUnaryInterceptor(interceptor any) Option {
	constructor := interceptorConstructor[grpc.UnaryServerInterceptor]("WithUnaryInterceptor", interceptor)
	return func(m *Config) { m.UnaryInterceptors = append(m.UnaryInterceptors, constructor) }
}

// WithStreamInterceptor appends a stream interceptor, applied after the built-in
// trio (code-only). Like WithUnaryInterceptor it also accepts a constructor.
func WithStreamInterceptor(interceptor any) Option {
	constructor := interceptorConstructor[grpc.StreamServerInterceptor]("WithStreamInterceptor", interceptor)
	return func(m *Config) { m.StreamInterceptors = append(m.StreamInterceptors, constructor) }
}

// interceptorConstructor turns a ready interceptor or a constructor of one into
// a constructor, so both kinds keep their registration order in one list.
func interceptorConstructor[T any](option string, interceptor any) lakta.Constructor {
	want := reflect.TypeFor[T]()

	if v := reflect.ValueOf(interceptor); v.IsValid() && v.Type().ConvertibleTo(want) {
		ready, _ := v.Convert(want).Interface().(T)
		return lakta.NewConstructor(func() T { return ready })
	}

	constructor := lakta.NewConstructor(interceptor)
	if provides := constructor.Provides(); len(provides) == 0 || !provides[0].ConvertibleTo(want) {
		panic(fmt.Sprintf("grpcserver.%s: %T is neither a %v nor a constructor returning one", option, interceptor, want))
	}

	return constructor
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

// KeepaliveServerParameters returns generous keepalive parameters for the server.
func (c *Config) KeepaliveServerParameters() keepalive.ServerParameters {
	return keepalive.ServerParameters{
		MaxConnectionIdle: defaultMaxConnectionIdle,
		Time:              defaultKeepaliveTime,
		Timeout:           defaultKeepaliveTimeout,
	}
}

// KeepaliveEnforcementPolicy returns the server's keepalive enforcement policy.
func (c *Config) KeepaliveEnforcementPolicy() keepalive.EnforcementPolicy {
	return keepalive.EnforcementPolicy{
		MinTime:             defaultEnforcementMinTime,
		PermitWithoutStream: true,
	}
}
