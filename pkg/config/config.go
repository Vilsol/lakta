// Package config provides a configuration system for Lakta using koanf.
// It supports loading configuration from YAML, JSON, and TOML files,
// environment variables, and CLI flags with hot-reload support.
package config

import (
	"maps"
	"os"
	"time"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

const (
	defaultEnvPrefix     = "LAKTA_"
	defaultConfigName    = "lakta"
	defaultDebounceDelay = 100 * time.Millisecond
	defaultDrainDelay    = 5 * time.Second
	envProfileVar        = "LAKTA_PROFILE"

	moduleType    = "config"
	keyDrainDelay = "drain_delay"
)

// ReloadNotifier is an alias for lakta.ReloadNotifier.
type ReloadNotifier = lakta.ReloadNotifier

// Config holds the configuration for the config module. Only DrainDelay is
// read from configuration (at modules.config.config.default); how
// configuration is found and loaded cannot itself be configuration.
type Config struct {
	// EnvPrefix specifies the prefix for environment variables used to override configuration values.
	EnvPrefix string `code_only:"true" koanf:"-"`

	// ConfigDirs specifies the directories to search for configuration files in the given order.
	ConfigDirs []string `code_only:"true" koanf:"-"`

	// ConfigName specifies the base name of the configuration file without its file extension.
	ConfigName string `code_only:"true" koanf:"-"`

	// Args contains the command-line arguments to be parsed for configuration overrides.
	Args []string `code_only:"true" koanf:"-"`

	// DebounceDelay is how long to wait after a file change event before reloading config.
	// Defaults to 100ms. Set to a lower value in tests.
	DebounceDelay time.Duration `code_only:"true" koanf:"-"`

	// Profile selects an environment overlay file (lakta.<Profile>.<ext>) loaded
	// after the base config so its keys win. Empty disables the overlay.
	// Defaults from the LAKTA_PROFILE env var.
	Profile string `code_only:"true" koanf:"-"`

	// Values are programmatic overrides keyed by dotted koanf path. They are
	// applied after CLI flags, so they win over every other layer, and they are
	// replayed on reload. Meant for values known only at runtime (tests).
	Values map[string]any `code_only:"true" koanf:"-"`

	// Strict makes a config section that no module in the service reads a
	// startup error instead of a warning. Leave it off when several services
	// share one config file.
	Strict bool `code_only:"true" koanf:"-"`

	// DrainDelay is how long the service keeps serving after a shutdown signal
	// (SIGTERM, SIGINT) while its readiness checks report not ready, before
	// its servers stop accepting. It covers the time a load balancer needs to
	// stop routing to the instance. Under the dev and test profiles the
	// default is 0 instead; a value set here or with WithDrainDelay applies
	// under every profile.
	DrainDelay time.Duration `koanf:"drain_delay"`

	// drainDelaySet records that WithDrainDelay chose the delay, so the dev and
	// test profiles do not zero it.
	drainDelaySet bool
}

// Validate rejects a negative drain delay.
func (c *Config) Validate() error {
	if c.DrainDelay < 0 {
		return oops.Errorf("%s must not be negative, got %s", keyDrainDelay, c.DrainDelay)
	}

	return nil
}

// Option manipulates Config.
type Option func(cfg *Config)

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		EnvPrefix:     defaultEnvPrefix,
		ConfigDirs:    []string{".", "./config", "/etc/lakta"},
		ConfigName:    defaultConfigName,
		Args:          nil,
		DebounceDelay: defaultDebounceDelay,
		Profile:       os.Getenv(envProfileVar),
		DrainDelay:    defaultDrainDelay,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return Apply(NewDefaultConfig(), options...)
}

// WithEnvPrefix sets the environment variable prefix (default: "LAKTA_").
func WithEnvPrefix(prefix string) Option {
	return func(cfg *Config) {
		cfg.EnvPrefix = prefix
	}
}

// WithConfigDirs sets directories to search for config files.
func WithConfigDirs(dirs ...string) Option {
	return func(cfg *Config) {
		cfg.ConfigDirs = dirs
	}
}

// WithConfigName sets the base config file name without extension (default: "lakta").
func WithConfigName(name string) Option {
	return func(cfg *Config) {
		cfg.ConfigName = name
	}
}

// WithDebounceDelay sets how long to wait after a file change before reloading (default: 100ms).
func WithDebounceDelay(d time.Duration) Option {
	return func(cfg *Config) {
		cfg.DebounceDelay = d
	}
}

// WithArgs sets CLI arguments to parse for config overrides.
func WithArgs(args []string) Option {
	return func(cfg *Config) {
		cfg.Args = args
	}
}

// WithProfile sets the environment profile overlay (e.g. "prod" loads
// lakta.prod.<ext> after the base file). Overrides the LAKTA_PROFILE default.
func WithProfile(name string) Option {
	return func(cfg *Config) {
		cfg.Profile = name
	}
}

// WithValues adds programmatic overrides keyed by dotted koanf path (e.g.
// "modules.http.connect.default.port"). They take precedence over files, env
// vars and CLI flags and survive reloads.
func WithValues(values map[string]any) Option {
	return func(cfg *Config) {
		if cfg.Values == nil {
			cfg.Values = make(map[string]any, len(values))
		}
		maps.Copy(cfg.Values, values)
	}
}

// WithDrainDelay sets how long the service keeps serving, reporting not ready,
// after a shutdown signal (default: 5s, and 0 under the dev and test
// profiles). The drain_delay config key overrides it.
func WithDrainDelay(d time.Duration) Option {
	return func(cfg *Config) {
		cfg.DrainDelay = d
		cfg.drainDelaySet = true
	}
}

// WithStrict makes config sections that no module reads a startup error
// instead of a warning.
func WithStrict() Option {
	return func(cfg *Config) {
		cfg.Strict = true
	}
}

// Apply applies options to a copy of defaults and returns the result.
func Apply[C any, O ~func(*C)](defaults C, opts ...O) C { //nolint:ireturn
	for _, o := range opts {
		o(&defaults)
	}
	return defaults
}
