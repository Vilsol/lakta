package flags

import (
	"context"
	"log/slog"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// Module provides config-driven [Flags] via DI, hot-reloaded on config change.
type Module struct {
	config.Base[Config]

	config Config
	flags  *Flags
}

// NewModule creates a new feature flags module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryFeatures, "flags", m.config.Name, &m.config)

	return m
}

// Init parses the flag definitions and provides [Flags] to the injector.
func (m *Module) Init() (*Flags, error) {
	snap, err := parseSnapshot(m.config.Flags)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to parse feature flags")
	}

	m.flags = newFlags(snap)

	return m.flags, nil
}

// OnReload re-parses flag definitions from the reloaded config, keeping the
// previous snapshot if the new one fails to parse.
// The OnReload contract provides no context, so use the default logger.
func (m *Module) OnReload(k *koanf.Koanf) {
	if m.flags == nil {
		return
	}

	// Fresh Config so stale flags from the previous load can't linger.
	cfg := Config{Name: m.config.Name}
	if err := config.UnmarshalKoanf(&cfg, k, m.ConfigPath()); err != nil {
		slog.Error("failed to reload feature flags config, keeping previous flags", slog.Any("error", err))
		return
	}
	snap, err := parseSnapshot(cfg.Flags)
	if err != nil {
		slog.Error("failed to parse reloaded feature flags, keeping previous flags", slog.Any("error", err))
		return
	}

	m.config = cfg
	m.flags.swap(snap)
}

// Shutdown is a no-op for the flags module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
