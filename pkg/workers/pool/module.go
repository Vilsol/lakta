package pool

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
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

// Init builds the task pipeline and the pools, and provides the [Registry] to
// the injector.
func (m *Module) Init(ctx context.Context) (*Registry, error) {
	runner, err := lakta.BuildTaskRunner(ctx, m.config.Slots, &m.config)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build worker pool task pipeline")
	}

	pools := make(map[string]*Pool)
	for name, cfg := range m.config.MergedPools() {
		pools[name] = newPool(cfg, runner, lakta.Task{Kind: lakta.TaskPool, Name: name, Instance: m.Name()})
	}

	m.registry = &Registry{pools: pools}

	return m.registry, nil
}

// Constructors returns the pipeline's slot constructors, so what they take
// from DI is a declared dependency of the module.
func (m *Module) Constructors() []lakta.Constructor {
	return m.config.Slots.Constructors()
}

// Shutdown closes all pools, draining queued tasks.
func (m *Module) Shutdown(ctx context.Context) error {
	return oops.Wrapf(m.registry.close(ctx), "failed to close worker pools")
}
