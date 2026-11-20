package bus

import (
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

// Config represents configuration for the event bus [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// BufferSize is the queue capacity for each async subscription.
	BufferSize int `koanf:"buffer_size"`
}

// Validate checks the rules tags cannot express.
func (c *Config) Validate() error {
	if c.BufferSize < 1 {
		return oops.Errorf("buffer_size must be at least 1")
	}
	return nil
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		BufferSize: defaultBufferSize,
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
