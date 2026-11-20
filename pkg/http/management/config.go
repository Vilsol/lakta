package management

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

const (
	defaultPort              = 8081
	defaultReadHeaderTimeout = 5 * time.Second
)

// Config represents configuration for the management server [Module].
type Config struct {
	// Name is the instance name.
	Name string `koanf:"-"`

	// Host specifies the address for the server to bind to.
	Host string `koanf:"host" native:"Addr"`

	// Port represents the port number on which the server listens.
	Port uint16 `koanf:"port"`

	// ReadHeaderTimeout bounds reading request headers, as a slowloris guard.
	// Zero means no limit.
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" native:"ReadHeaderTimeout"`

	// Native sets the net/http Server fields this Config has no key of its own
	// for, by the snake_case name of the field. A key left unset keeps
	// net/http's default. The server is plaintext, so TLS is not among them.
	Native config.Native[http.Server] `koanf:"native" native:"TLSConfig"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:              config.DefaultInstanceName,
		Host:              "0.0.0.0",
		Port:              defaultPort,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// HTTPServer returns the http.Server the configuration describes: the native
// block and this Config's own keys. The module adds the handler.
func (c *Config) HTTPServer() *http.Server {
	server := &http.Server{ReadHeaderTimeout: c.ReadHeaderTimeout}
	c.Native.Apply(server)

	return server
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
