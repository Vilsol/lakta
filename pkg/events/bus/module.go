package bus

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// Module provides an in-process typed event [Bus] via DI.
type Module struct {
	config.Base[Config]

	config Config
	bus    *Bus
}

// NewModule creates a new event bus module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryEvents, "bus", m.config.Name, &m.config)

	return m
}

// Init builds the async delivery pipeline, creates the bus and provides it to
// the injector.
func (m *Module) Init(ctx context.Context) (*Bus, error) {
	runner, err := lakta.BuildTaskRunner(ctx, m.config.Slots, &m.config)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build event bus task pipeline")
	}

	m.bus = newBus(m.config.BufferSize, runner, m.Name())

	return m.bus, nil
}

// Constructors returns the pipeline's slot constructors, so what they take
// from DI is a declared dependency of the module.
func (m *Module) Constructors() []lakta.Constructor {
	return m.config.Slots.Constructors()
}

// Shutdown closes the bus, draining queued async events.
func (m *Module) Shutdown(ctx context.Context) error {
	return m.bus.Close(ctx)
}
