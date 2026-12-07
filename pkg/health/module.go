package health

import (
	"context"
	"errors"
	"slices"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
)

// LifecycleCheck is the name of the built-in check that fails while the
// service is draining.
const LifecycleCheck = "lifecycle"

var errDraining = errors.New("draining: the service is shutting down")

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

// Init creates the health instance and provides it. Under a runtime it also
// registers the lifecycle check (unless drain_check is off), so every
// readiness answer built on the instance turns not-ready the moment the
// service starts draining.
func (m *Module) Init(_ context.Context, lifecycle lakta.Optional[*lakta.Lifecycle]) (*health.Health, error) {
	checks := m.config.Checks
	if l, ok := lifecycle.Get(); ok && m.config.DrainCheck {
		checks = append(slices.Clip(checks), lifecycleCheck(l))
	}

	opts := make([]health.Option, 0, 1+len(checks))
	opts = append(opts, health.WithComponent(m.config.GetComponent()))

	for _, check := range checks {
		opts = append(opts, health.WithChecks(check))
	}

	h, err := health.New(opts...)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to create health instance")
	}

	m.health = h

	return m.health, nil
}

func lifecycleCheck(l *lakta.Lifecycle) health.Config {
	return health.Config{
		Name: LifecycleCheck,
		Check: func(context.Context) error {
			if l.Draining() {
				return errDraining
			}

			return nil
		},
	}
}

// Shutdown is a no-op for the health module
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
