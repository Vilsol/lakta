package grpcclient

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const (
	defaultKeepaliveTime    = 30 * time.Second
	defaultKeepaliveTimeout = 20 * time.Second

	// grpc-go raises a shorter client ping interval to this.
	minKeepaliveTime = 10 * time.Second
)

// ClientRegistrar registers typed gRPC clients against a connection.
type ClientRegistrar func(ctx context.Context, conn *grpc.ClientConn)

// Config holds gRPC client connection settings.
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Target specifies the target address for the gRPC client connection.
	Target string `koanf:"target" required:"true"`

	// Insecure determines whether transport credentials should use an insecure configuration.
	Insecure bool `koanf:"insecure"`

	// Keepalive configures HTTP/2 keepalive pings.
	Keepalive Keepalive `koanf:"keepalive"`

	// TLS configures file-path based transport security (client cert for mutual
	// TLS, CA bundle to verify the server). Ignored if Insecure or Credentials is set.
	TLS config.TLS `koanf:"tls"`

	// Credentials specifies the transport credentials for the gRPC connection,
	// e.g. a SPIFFE/SPIRE source; takes precedence over Insecure and TLS.
	Credentials credentials.TransportCredentials `code_only:"WithCredentials" koanf:"-"`

	// ClientRegistrars contains a list of functions to register typed gRPC clients with a client connection during setup.
	ClientRegistrars []ClientRegistrar `code_only:"WithClient" koanf:"-"`

	// UnaryInterceptors wrap every unary call, the first one outermost (code-only).
	UnaryInterceptors []lakta.Constructor `code_only:"WithUnaryInterceptor" koanf:"-"`

	// StreamInterceptors wrap every streaming call, the first one outermost (code-only).
	StreamInterceptors []lakta.Constructor `code_only:"WithStreamInterceptor" koanf:"-"`

	// PropagateRequestID sends the ID of the request being served
	// (lakta.RequestID) on every outgoing call as x-request-id metadata. On by
	// default (code-only).
	PropagateRequestID bool `code_only:"WithRequestIDPropagation" koanf:"-"`

	// ExtraDialOptions are passed to grpc.NewClient after the module's own (code-only).
	ExtraDialOptions []grpc.DialOption `code_only:"WithDialOptions" koanf:"-"`

	// clientTypes are the client types WithClient registers, for Provides().
	clientTypes []reflect.Type
}

// Keepalive holds the client's keepalive parameters.
type Keepalive struct {
	// Time is how long a connection may see no activity before the client
	// pings the server.
	Time time.Duration `koanf:"time"`

	// Timeout is how long the client waits for a ping to be acknowledged
	// before closing the connection.
	Timeout time.Duration `koanf:"timeout"`

	// PermitWithoutStream sends pings while no RPC is in flight. Servers
	// commonly disconnect clients that do so without their permission.
	PermitWithoutStream bool `koanf:"permit_without_stream"`
}

// Validate rejects the values grpc-go would replace with its own defaults.
func (k Keepalive) Validate() error {
	var problems []error

	if k.Time < minKeepaliveTime {
		problems = append(problems, oops.Errorf("time must be at least %s, got %s", minKeepaliveTime, k.Time))
	}
	if k.Timeout <= 0 {
		problems = append(problems, oops.Errorf("timeout must be positive, got %s", k.Timeout))
	}

	return errors.Join(problems...)
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:   config.DefaultInstanceName,
		Target: "localhost:50051",
		Keepalive: Keepalive{
			Time:    defaultKeepaliveTime,
			Timeout: defaultKeepaliveTimeout,
		},
		ClientRegistrars:   make([]ClientRegistrar, 0),
		PropagateRequestID: true,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// GetCredentials resolves the transport credentials: explicit Credentials win,
// then Insecure, then TLS file paths, otherwise nil (gRPC then rejects the dial
// unless the caller supplies credentials, i.e. fail-closed).
func (c *Config) GetCredentials() (credentials.TransportCredentials, error) { //nolint:ireturn
	if c.Credentials != nil {
		return c.Credentials, nil
	}
	if c.Insecure {
		return insecure.NewCredentials(), nil
	}

	tlsCfg, err := c.TLS.ClientConfig()
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build client TLS config")
	}
	if tlsCfg != nil {
		return credentials.NewTLS(tlsCfg), nil
	}

	return nil, nil
}

// KeepaliveParams returns the client's keepalive parameters.
func (c *Config) KeepaliveParams() keepalive.ClientParameters {
	return keepalive.ClientParameters{
		Time:                c.Keepalive.Time,
		Timeout:             c.Keepalive.Timeout,
		PermitWithoutStream: c.Keepalive.PermitWithoutStream,
	}
}

// DialOptions returns grpc.DialOption slice for creating a client connection.
// The interceptors and the WithDialOptions extras are not among them: the
// module builds the former from DI at Init and appends the latter last.
func (c *Config) DialOptions() ([]grpc.DialOption, error) {
	opts := []grpc.DialOption{
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithKeepaliveParams(c.KeepaliveParams()),
	}

	creds, err := c.GetCredentials()
	if err != nil {
		return nil, err
	}
	if creds != nil {
		opts = append(opts, grpc.WithTransportCredentials(creds))
	}

	return opts, nil
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithCredentials sets explicit transport credentials, overriding Insecure and
// TLS file config. Use for in-process sources such as SPIFFE/SPIRE (code-only).
func WithCredentials(creds credentials.TransportCredentials) Option {
	return func(m *Config) { m.Credentials = creds }
}

// WithClient registers a typed client constructor (code-only).
func WithClient[T any](constructor func(grpc.ClientConnInterface) T) Option {
	return func(m *Config) {
		m.clientTypes = append(m.clientTypes, reflect.TypeFor[T]())
		m.ClientRegistrars = append(m.ClientRegistrars, func(ctx context.Context, conn *grpc.ClientConn) {
			lakta.ProvideValue(ctx, constructor(conn))
		})
	}
}

// WithUnaryInterceptor appends a unary client interceptor (code-only);
// interceptors run in the order given, the first one outermost. interceptor is
// either a grpc.UnaryClientInterceptor or a constructor returning one
// (optionally with an error), whose parameters are resolved from DI at Init:
//
//	grpcclient.WithUnaryInterceptor(resgrpc.NewUnaryClientInterceptor("upstream"))
func WithUnaryInterceptor(interceptor any) Option {
	constructor := lakta.ConstructorFor[grpc.UnaryClientInterceptor]("grpcclient.WithUnaryInterceptor", interceptor)
	return func(m *Config) { m.UnaryInterceptors = append(m.UnaryInterceptors, constructor) }
}

// WithStreamInterceptor appends a stream client interceptor (code-only). Like
// WithUnaryInterceptor it also accepts a constructor.
func WithStreamInterceptor(interceptor any) Option {
	constructor := lakta.ConstructorFor[grpc.StreamClientInterceptor]("grpcclient.WithStreamInterceptor", interceptor)
	return func(m *Config) { m.StreamInterceptors = append(m.StreamInterceptors, constructor) }
}

// WithRequestIDPropagation turns forwarding of the current request ID on or
// off (code-only). It is on by default: a call made while serving a request
// carries that request's ID as x-request-id metadata, replacing one the caller
// put there, so a lakta server downstream logs the same ID. Turn it off for a
// service outside your control that should not see internal IDs:
//
//	grpcclient.WithRequestIDPropagation(false)
func WithRequestIDPropagation(enabled bool) Option {
	return func(m *Config) { m.PropagateRequestID = enabled }
}

// WithDialOptions passes options straight to grpc.NewClient, after the
// module's own (code-only): the escape hatch for what the module does not
// model, such as a service config or default call options.
func WithDialOptions(opts ...grpc.DialOption) Option {
	return func(m *Config) { m.ExtraDialOptions = append(m.ExtraDialOptions, opts...) }
}
