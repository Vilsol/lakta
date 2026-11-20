package health

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
)

// Module provides health check functionality using hellofresh/health-go
type Module struct {
	config.Base[Config]

	config Config
	health *health.Health
}

// NewModule creates a new health check module
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHealth, "health", m.config.Name, &m.config)

	return m
}

// Init creates the health instance and provides it
func (m *Module) Init(_ context.Context) (*health.Health, error) {
	opts := make([]health.Option, 0, 1+len(m.config.Checks))
	opts = append(opts, health.WithComponent(m.config.GetComponent()))

	for _, check := range m.config.Checks {
		opts = append(opts, health.WithChecks(check))
	}

	h, err := health.New(opts...)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to create health instance")
	}

	m.health = h

	return m.health, nil
}

// Shutdown is a no-op for the health module
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
