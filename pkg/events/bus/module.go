package bus

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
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

// Init creates the bus and provides it to the injector.
func (m *Module) Init() *Bus {
	m.bus = NewBus(m.config.BufferSize)
	return m.bus
}

// Shutdown closes the bus, draining queued async events.
func (m *Module) Shutdown(ctx context.Context) error {
	return m.bus.Close(ctx)
}
