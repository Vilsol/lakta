package memory

import (
	"maps"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

// Spec declares one named cache's sizing. v1 keys only — refresh_after and
// max_weight are intentionally trimmed.
type Spec struct {
	MaxSize     int           `koanf:"max_size"`     // entry-count bound -> otter MaximumSize; 0 = unbounded
	TTL         time.Duration `koanf:"ttl"`          // expire-after-write; 0 = none
	TTLAccess   time.Duration `koanf:"ttl_access"`   // expire-after-access; 0 = none
	RecordStats bool          `koanf:"record_stats"` // attach the otel StatsRecorder
}

// Validate rejects negative sizing, which would otherwise read as "none". Specs
// are map entries, which are validated by value, hence the value receiver.
func (s Spec) Validate() error {
	if s.MaxSize < 0 {
		return oops.Errorf("max_size must not be negative")
	}
	if s.TTL < 0 {
		return oops.Errorf("ttl must not be negative")
	}
	if s.TTLAccess < 0 {
		return oops.Errorf("ttl_access must not be negative")
	}
	return nil
}

// Config mirrors pool.Config: config Caches overlay code-only CodeCaches by name.
type Config struct {
	// Instance name.
	Name string `koanf:"-"`

	// Caches holds config-declared caches. Prefer snake_case names; hyphens
	// cannot be overridden via environment variables.
	Caches map[string]Spec `koanf:"caches" reload:"true"`

	// CodeCaches holds caches registered via WithCache (code-only); a config
	// entry with the same name replaces it wholesale.
	CodeCaches map[string]Spec `code_only:"WithCache" koanf:"-"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name: config.DefaultInstanceName,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// MergedCaches combines code-registered and config-defined caches; config wins
// per name.
func (c *Config) MergedCaches() map[string]Spec {
	merged := make(map[string]Spec, len(c.CodeCaches)+len(c.Caches))
	maps.Copy(merged, c.CodeCaches)
	maps.Copy(merged, c.Caches)
	return merged
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithCache registers a cache in code (code-only); config with the same name
// takes precedence.
func WithCache(name string, spec Spec) Option {
	return func(m *Config) {
		if m.CodeCaches == nil {
			m.CodeCaches = make(map[string]Spec)
		}
		m.CodeCaches[name] = spec
	}
}
