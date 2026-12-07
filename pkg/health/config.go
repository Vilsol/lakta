package health

import (
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/hellofresh/health-go/v5"
)

// Config represents configuration for health check [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// ComponentName defines the name of the component.
	ComponentName string `koanf:"component_name"`

	// ComponentVersion represents the version of the component.
	ComponentVersion string `koanf:"component_version"`

	// DrainCheck registers the built-in "lifecycle" check, which fails from
	// the moment the service receives a shutdown signal, so readiness turns
	// not-ready for the drain delay. Turn it off for an instance that answers
	// liveness only: a draining service is still alive.
	DrainCheck bool `koanf:"drain_check"`

	// Checks defines a list of health check configurations for the module.
	Checks []health.Config `code_only:"WithCheck" koanf:"-"`
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:             config.DefaultInstanceName,
		ComponentName:    "",
		ComponentVersion: "",
		DrainCheck:       true,
		Checks:           nil,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// GetComponent returns the health.Component from config fields.
func (c *Config) GetComponent() health.Component {
	return health.Component{
		Name:    c.ComponentName,
		Version: c.ComponentVersion,
	}
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithCheck adds a health check to be registered on initialization (code-only).
func WithCheck(check health.Config) Option {
	return func(m *Config) {
		m.Checks = append(m.Checks, check)
	}
}
