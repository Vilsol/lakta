package tint

import (
	"io"
	"log/slog"
	"math"
	"os"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/lmittmann/tint"
)

// Config represents configuration for Tint [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Writer specifies the output destination for logs.
	Writer io.Writer `code_only:"WithWriter" koanf:"-"`

	// TimeFormat is the Go time layout of log timestamps; empty uses tint's own
	// layout.
	TimeFormat string `koanf:"time_format" native:"TimeFormat"`

	// Native sets the tint.Options fields this Config has no key of its own
	// for, by the snake_case name of the field.
	Native config.Native[tint.Options] `koanf:"native"`
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		Writer:     os.Stderr,
		TimeFormat: time.RFC3339,
		Native:     config.NewNative(tint.Options{AddSource: true}),
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// TintOptions returns tint.Options: the native block with this Config's own
// values applied on top.
// Level is set to accept all messages; filtering is handled by the slog module's levelFilter.
func (c *Config) TintOptions() *tint.Options {
	opts := &tint.Options{}
	c.Native.Apply(opts)

	opts.Level = slog.Level(math.MinInt)
	opts.TimeFormat = c.TimeFormat

	return opts
}

// NewHandler creates a new tint handler with config values applied.
func (c *Config) NewHandler() slog.Handler {
	return tint.NewTextHandler(c.Writer, c.TintOptions())
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithWriter sets the output writer (code-only, cannot be configured via files).
func WithWriter(writer io.Writer) Option {
	return func(m *Config) { m.Writer = writer }
}
