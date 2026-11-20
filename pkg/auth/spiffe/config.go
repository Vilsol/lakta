package spiffe

import (
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// Config represents configuration for the SPIFFE [Module].
type Config struct {
	// Name is the instance name.
	Name string `koanf:"-"`

	// SocketPath is the Workload API address, e.g. unix:///spiffe-workload-api/spire-agent.sock.
	SocketPath string `koanf:"socket_path" required:"true"`

	// TrustDomain is the trust domain peers must belong to.
	TrustDomain string `koanf:"trust_domain" required:"true"`
}

// Validate checks the rules tags cannot express.
func (c *Config) Validate() error {
	if c.TrustDomain == "" {
		return nil
	}

	_, err := spiffeid.TrustDomainFromString(c.TrustDomain)

	return oops.Wrapf(err, "invalid trust_domain %q", c.TrustDomain)
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{Name: config.DefaultInstanceName}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// Option configures the Module.
type Option func(*Config)

// WithName sets the instance name for this module.
func WithName(name string) Option { return func(c *Config) { c.Name = name } }
