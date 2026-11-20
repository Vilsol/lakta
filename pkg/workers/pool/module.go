package pool

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

// Module provides a [Registry] of named worker pools via DI.
type Module struct {
	config.Base[Config]

	config   Config
	registry *Registry
}

// NewModule creates a new worker pool module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryWorkers, "pool", m.config.Name, &m.config)

	return m
}

// Init builds the pools and provides the [Registry] to the injector.
func (m *Module) Init() *Registry {
	pools := make(map[string]*Pool)
	for name, cfg := range m.config.MergedPools() {
		pools[name] = New(cfg)
	}

	m.registry = &Registry{pools: pools}

	return m.registry
}

// Shutdown closes all pools, draining queued tasks.
func (m *Module) Shutdown(ctx context.Context) error {
	return oops.Wrapf(m.registry.close(ctx), "failed to close worker pools")
}
