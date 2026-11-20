package flags

import (
	"github.com/Vilsol/lakta/pkg/config"
)

// Config represents configuration for the feature flags [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Flags holds the raw flag definitions: scalars for plain values, or
	// {value, rollout} objects for percentage rollouts. Prefer snake_case
	// flag names; hyphens cannot be overridden via environment variables.
	Flags map[string]any `koanf:"flags" reload:"true"`
}

// Validate reports malformed flag definitions.
func (c *Config) Validate() error {
	_, err := parseSnapshot(c.Flags)
	return err
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name: config.DefaultInstanceName,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}
