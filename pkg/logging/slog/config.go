package slog

import (
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

// Log level string representations.
// Built-in output formats.
const (
	FormatJSON = "json"
	FormatText = "text"
)

const (
	levelDebug   = "debug"
	levelInfo    = "info"
	levelWarn    = "warn"
	levelWarning = "warning"
	levelError   = "error"
)

// Config represents configuration for slog [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Level is the default log level; "warning" is the same as "warn".
	Level string `enum:"debug,info,warn,warning,error" koanf:"level" reload:"true"`

	// Levels overrides the level per package path prefix, with the same level
	// names as Level.
	Levels map[string]string `koanf:"levels" reload:"true"`

	// Global makes this instance's logger the process-wide slog default, which
	// code logging without a context or an injected logger writes to. Only one
	// instance in a runtime may claim it: set it to false on the others, which
	// then serve their logger through DI only.
	Global bool `koanf:"global"`

	// Format selects a built-in output handler: "json" (stdlib JSON with keys
	// time, level, message) or "text" (tint, for local development). Empty uses
	// the slog.Handler another module provides in DI.
	Format string `enum:"json,text" koanf:"format"`

	// Service is added to every line as "service" when Format is set.
	Service string `koanf:"service"`

	// Version is added to every line as "version" when Format is set.
	Version string `koanf:"version"`

	// TimeFormat is the Go time layout of the "text" format's timestamps; empty
	// uses tint's own layout. The "json" format always writes RFC 3339.
	TimeFormat string `koanf:"time_format"`

	// SpanEvents copies every log line written under a recording span into that
	// span as a "log_record" event with the line's message, level and
	// attributes. Off by default: the lines are already tied to the trace by
	// their trace_id and span_id, and an event per line makes every span larger.
	SpanEvents bool `koanf:"span_events"`

	// Writer receives built-in handler output.
	Writer io.Writer `code_only:"WithWriter" koanf:"-"`

	// levelParsed stores the parsed log level from the Level field.
	levelParsed slog.Level

	// levelsParsed holds the parsed per-package log levels.
	levelsParsed map[string]slog.Level
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		Level:      levelInfo,
		Global:     true,
		SpanEvents: false,
		TimeFormat: time.RFC3339,
		Writer:     os.Stdout,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// Validate checks the level names the enum tag cannot: an empty default level
// and the values of the per-package map.
func (c *Config) Validate() error {
	var problems []error

	if c.Level == "" {
		problems = append(problems, oops.Errorf("level must not be empty"))
	}

	for _, pkg := range slices.Sorted(maps.Keys(c.Levels)) {
		if _, err := parseLevel(c.Levels[pkg]); err != nil {
			problems = append(problems, oops.Wrapf(err, "levels.%s", pkg))
		}
	}

	return errors.Join(problems...)
}

// ParseLevel parses the string level into slog.Level.
func (c *Config) ParseLevel() error {
	level, err := parseLevel(c.Level)
	if err != nil {
		return err
	}

	c.levelParsed = level

	return nil
}

// ParseLevels parses all per-package level strings into slog.Levels.
func (c *Config) ParseLevels() error {
	if len(c.Levels) == 0 {
		return nil
	}

	parsed := make(map[string]slog.Level, len(c.Levels))
	for pkg, lvl := range c.Levels {
		level, err := parseLevel(lvl)
		if err != nil {
			return oops.Wrapf(err, "levels.%s", pkg)
		}
		parsed[pkg] = level
	}

	c.levelsParsed = parsed

	return nil
}

// parseLevel accepts a level name in any case: the per-package levels map has
// no enum tag to normalize it at load the way the top-level level is.
func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case levelDebug:
		return slog.LevelDebug, nil
	case levelInfo:
		return slog.LevelInfo, nil
	case levelWarn, levelWarning:
		return slog.LevelWarn, nil
	case levelError:
		return slog.LevelError, nil
	default:
		return 0, oops.Errorf("unknown log level %q (want debug, info, warn, warning or error)", s)
	}
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithWriter sets where built-in handlers write.
func WithWriter(w io.Writer) Option {
	return func(m *Config) { m.Writer = w }
}
