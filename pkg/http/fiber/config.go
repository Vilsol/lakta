package fiberserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
)

const (
	defaultPort = 8080

	defaultReadTimeout  = 30 * time.Second
	defaultWriteTimeout = 60 * time.Second
	defaultIdleTimeout  = 120 * time.Second
)

// Router registers routes on a fiber app. It is the simplest shape WithRouter
// accepts; see WithRouter for routers that receive dependencies.
type Router func(app *fiber.App)

// Config represents configuration for HTTP Fiber server [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Host specifies the server's hostname or IP address to bind.
	Host string `koanf:"host"`

	// Port specifies the port number the server listens on.
	Port uint16 `koanf:"port"`

	// HealthPath defines the endpoint path for the health check.
	HealthPath string `koanf:"health_path"`

	// AppName is the application name fiber reports.
	AppName string `koanf:"app_name" native:"AppName"`

	// ReadTimeout bounds reading a full request including its body. Zero means
	// no limit.
	ReadTimeout time.Duration `koanf:"read_timeout" native:"ReadTimeout"`

	// WriteTimeout bounds writing a response. Zero means no limit; streaming or
	// long-lived endpoints may need that or a larger value.
	WriteTimeout time.Duration `koanf:"write_timeout" native:"WriteTimeout"`

	// IdleTimeout bounds the wait for the next request on a keep-alive
	// connection. Zero uses ReadTimeout.
	IdleTimeout time.Duration `koanf:"idle_timeout" native:"IdleTimeout"`

	// DefaultDeadline bounds how long a request may be handled, as a deadline
	// on the request context: a handler that returns the context's error once
	// it has passed is answered 504. Zero means no deadline. The health route
	// is exempt. HTTP clients send no deadline of their own, so unlike the RPC
	// transports there is no max_deadline to cap one.
	DefaultDeadline time.Duration `koanf:"default_deadline"`

	// BodyLimit is the largest request body accepted, in bytes.
	BodyLimit int `koanf:"body_limit" native:"BodyLimit"`

	// ReadBufferSize is the per-connection read buffer in bytes, which also
	// caps the request line plus headers.
	ReadBufferSize int `koanf:"read_buffer_size" native:"ReadBufferSize"`

	// WriteBufferSize is the per-connection write buffer in bytes.
	WriteBufferSize int `koanf:"write_buffer_size" native:"WriteBufferSize"`

	// ProxyHeader names the header c.IP() reads the client address from, e.g.
	// X-Forwarded-For. Empty uses the TCP peer address.
	ProxyHeader string `koanf:"proxy_header" native:"ProxyHeader"`

	// TrustProxy makes ProxyHeader and the X-Forwarded-* headers count only
	// when the request comes from a proxy allowed by TrustProxyConfig.
	TrustProxy bool `koanf:"trust_proxy" native:"TrustProxy"`

	// TrustProxyConfig lists the proxies trusted when TrustProxy is set.
	TrustProxyConfig TrustProxyConfig `koanf:"trust_proxy_config" native:"TrustProxyConfig"`

	// EnableIPValidation makes c.IP() and c.IPs() skip values that are not IP
	// addresses, at some cost per request.
	EnableIPValidation bool `koanf:"enable_ip_validation" native:"EnableIPValidation"`

	// TLS configures file-path based transport security. When unset the server
	// listens in plaintext.
	TLS config.TLS `koanf:"tls"`

	// Native sets the fiber.Config fields this Config has no key of its own
	// for, by the snake_case name of the field. A key left unset keeps fiber's
	// default.
	Native config.Native[fiber.Config] `koanf:"native"`

	// Defaults is the base fiber.Config for every setting this Config has no
	// field for; the native block and the fields above win over it. Its
	// ErrorHandler and StructValidator belong to the slots: Init fails when
	// either is set here while its slot still holds one.
	Defaults *fiber.Config `code_only:"WithDefaults" koanf:"-"`

	// TLSConfig overrides TLS with an explicit *tls.Config, e.g. a SPIFFE/SPIRE
	// source via tlsconfig.MTLSServerConfig(...). Takes precedence over TLS.
	TLSConfig *tls.Config `code_only:"WithTLSConfig" koanf:"-"`

	// Slots is the request pipeline (see Slot): the built-ins plus what
	// WithSlot and ReplaceSlot put there. It is applied before any router.
	Slots lakta.Slots `code_only:"WithSlot" koanf:"-"`

	// Routers are the router functions that register routes on the Fiber
	// application, invoked during Init in registration order.
	Routers []lakta.Constructor `code_only:"WithRouter" koanf:"-"`

	// MountedHooks receive the procedures the routers registered at the end of Init.
	MountedHooks []MountedHook `code_only:"WithMountedHook" koanf:"-"`
}

// TrustProxyConfig selects the proxies whose forwarding headers are believed.
type TrustProxyConfig struct {
	// Proxies lists trusted proxy IP addresses or CIDR ranges.
	Proxies []string `koanf:"proxies"`

	// Loopback trusts every loopback address (127.0.0.0/8, ::1).
	Loopback bool `koanf:"loopback"`

	// LinkLocal trusts every link-local address (169.254.0.0/16, fe80::/10).
	LinkLocal bool `koanf:"link_local"`

	// Private trusts every private address (10.0.0.0/8, 172.16.0.0/12,
	// 192.168.0.0/16, fc00::/7).
	Private bool `koanf:"private"`

	// UnixSocket trusts connections arriving over a Unix domain socket.
	UnixSocket bool `koanf:"unix_socket"`
}

// Validate rejects entries fiber would only warn about and then ignore.
func (c TrustProxyConfig) Validate() error {
	for _, proxy := range c.Proxies {
		if strings.Contains(proxy, "/") {
			if _, _, err := net.ParseCIDR(proxy); err != nil {
				return oops.Wrapf(err, "proxies entry %q is not a CIDR range", proxy)
			}
		} else if net.ParseIP(proxy) == nil {
			return oops.Errorf("proxies entry %q is not an IP address", proxy)
		}
	}

	return nil
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:            config.DefaultInstanceName,
		Host:            "0.0.0.0",
		Port:            defaultPort,
		ReadTimeout:     defaultReadTimeout,
		WriteTimeout:    defaultWriteTimeout,
		IdleTimeout:     defaultIdleTimeout,
		BodyLimit:       fiber.DefaultBodyLimit,
		ReadBufferSize:  fiber.DefaultReadBufferSize,
		WriteBufferSize: fiber.DefaultWriteBufferSize,
		Slots:           defaultSlots(),
		Routers:         make([]lakta.Constructor, 0),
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

// Validate checks the listen address and the sizes fiber would otherwise
// replace with its own defaults.
func (c *Config) Validate() error {
	var problems []error

	if _, err := c.AddrPort(); err != nil {
		problems = append(problems, err)
	}

	for _, size := range []struct {
		key   string
		value int
	}{
		{"body_limit", c.BodyLimit},
		{"read_buffer_size", c.ReadBufferSize},
		{"write_buffer_size", c.WriteBufferSize},
	} {
		if size.value <= 0 {
			problems = append(problems, oops.Errorf("%s must be positive, got %d", size.key, size.value))
		}
	}

	return errors.Join(problems...)
}

// ToFiberConfig returns Defaults with the native block and then this Config's
// own fields applied on top. The error handler and struct validator come from
// the slots and are set by the module at Init.
func (c *Config) ToFiberConfig() fiber.Config {
	cfg := fiber.Config{}
	if c.Defaults != nil {
		cfg = *c.Defaults
	}

	c.Native.Apply(&cfg)

	cfg.AppName = c.AppName
	cfg.ReadTimeout = c.ReadTimeout
	cfg.WriteTimeout = c.WriteTimeout
	cfg.IdleTimeout = c.IdleTimeout
	cfg.BodyLimit = c.BodyLimit
	cfg.ReadBufferSize = c.ReadBufferSize
	cfg.WriteBufferSize = c.WriteBufferSize
	cfg.ProxyHeader = c.ProxyHeader
	cfg.TrustProxy = c.TrustProxy
	cfg.TrustProxyConfig = fiber.TrustProxyConfig{
		Proxies:    c.TrustProxyConfig.Proxies,
		Loopback:   c.TrustProxyConfig.Loopback,
		LinkLocal:  c.TrustProxyConfig.LinkLocal,
		Private:    c.TrustProxyConfig.Private,
		UnixSocket: c.TrustProxyConfig.UnixSocket,
	}
	cfg.EnableIPValidation = c.EnableIPValidation

	return cfg
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithDefaults sets the base fiber.Config (code-only). Settings Config has no
// field for are used as given unless the native block of the configuration
// sets them. A setting that is also a Config field becomes
// that field's code default when it is set here, so configuration can still
// override it like any other default.
//
// The error handler and the struct validator are slots: set them with
// WithErrorHandler and WithStructValidator. Init fails when cfg carries either
// one while its slot still holds something, since the slot would replace it.
func WithDefaults(cfg fiber.Config) Option {
	return func(m *Config) {
		m.Defaults = &cfg

		seed(&m.AppName, cfg.AppName)
		seed(&m.ReadTimeout, cfg.ReadTimeout)
		seed(&m.WriteTimeout, cfg.WriteTimeout)
		seed(&m.IdleTimeout, cfg.IdleTimeout)
		seed(&m.BodyLimit, cfg.BodyLimit)
		seed(&m.ReadBufferSize, cfg.ReadBufferSize)
		seed(&m.WriteBufferSize, cfg.WriteBufferSize)
		seed(&m.ProxyHeader, cfg.ProxyHeader)
		seed(&m.TrustProxy, cfg.TrustProxy)
		seed(&m.EnableIPValidation, cfg.EnableIPValidation)
		seed(&m.TrustProxyConfig.Loopback, cfg.TrustProxyConfig.Loopback)
		seed(&m.TrustProxyConfig.LinkLocal, cfg.TrustProxyConfig.LinkLocal)
		seed(&m.TrustProxyConfig.Private, cfg.TrustProxyConfig.Private)
		seed(&m.TrustProxyConfig.UnixSocket, cfg.TrustProxyConfig.UnixSocket)

		if len(cfg.TrustProxyConfig.Proxies) > 0 {
			m.TrustProxyConfig.Proxies = cfg.TrustProxyConfig.Proxies
		}
	}
}

// seed copies v into dst unless v is the zero value, which in a fiber.Config
// literal means "not set".
func seed[T comparable](dst *T, v T) {
	var zero T
	if v != zero {
		*dst = v
	}
}

// WithRouter adds a router function, invoked during Init in registration order
// (code-only), after the slot pipeline is in place: middleware a router adds
// with app.Use or on a group runs inside it. The router takes the *fiber.App, optionally a context.Context,
// and any further parameters are resolved from DI; it may return an error:
//
//	func(app *fiber.App)
//	func(app *fiber.App, h *Handlers)
//	func(ctx context.Context, app *fiber.App, reg *auth.Registry) error
//
// It panics on any other shape, at the call site rather than at startup.
func WithRouter(router any) Option {
	appType := reflect.TypeFor[*fiber.App]()
	constructor := lakta.NewConstructor(router, appType)

	t := reflect.TypeOf(router)
	if !slices.Contains(slices.Collect(t.Ins()), appType) || len(constructor.Provides()) > 0 {
		panic(fmt.Sprintf("fiberserver: router %T must accept *fiber.App and return nothing or an error", router))
	}

	return func(m *Config) { m.Routers = append(m.Routers, constructor) }
}

// WithTLSConfig sets an explicit *tls.Config, overriding TLS file config. Use
// for in-process sources such as SPIFFE/SPIRE (code-only).
func WithTLSConfig(cfg *tls.Config) Option {
	return func(m *Config) { m.TLSConfig = cfg }
}

// ResolveTLS returns the effective *tls.Config: explicit TLSConfig wins,
// otherwise TLS file paths are loaded, otherwise nil (plaintext).
func (c *Config) ResolveTLS() (*tls.Config, error) {
	if c.TLSConfig != nil {
		return c.TLSConfig, nil
	}

	cfg, err := c.TLS.ServerConfig()

	return cfg, oops.Wrapf(err, "failed to build TLS config")
}
