package tint

import (
	"context"
	"log/slog"

	"github.com/Vilsol/lakta/pkg/config"
)

// Module provides a tint-based slog.Handler via DI.
type Module struct {
	config.Base[Config]

	config  Config
	handler slog.Handler
}

// NewModule creates a new tint logging module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryLogging, "tint", m.config.Name, &m.config)

	return m
}

// Init creates the tint handler and provides it.
func (m *Module) Init(_ context.Context) slog.Handler {
	m.handler = m.config.NewHandler()

	return m.handler
}

// Shutdown is a no-op for this module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
