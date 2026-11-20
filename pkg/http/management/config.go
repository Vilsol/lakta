package management

import (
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
	Host string `koanf:"host"`

	// Port represents the port number on which the server listens.
	Port uint16 `koanf:"port"`

	// ReadHeaderTimeout bounds reading request headers, as a slowloris guard.
	// Zero means no limit.
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout"`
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
