package policy

import (
	"context"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/failsafe-go/failsafe-go"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Module provides a [Registry] of named resilience policies via DI.
// Policies are static after Init: config hot-reload is deliberately not
// supported because circuit breakers hold runtime state that a reload would
// silently reset.
type Module struct {
	config.Base[Config]

	config   Config
	registry *Registry
}

// NewModule creates a new resilience policy module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryResilience, "policy", m.config.Name, &m.config)

	return m
}

// Init builds the policy executors and provides the [Registry] to the injector.
// Metrics go to the DI MeterProvider, or the global one when otel is absent.
func (m *Module) Init(mp lakta.Optional[otelmetric.MeterProvider]) (*Registry, error) {
	provider := otel.GetMeterProvider()
	if p, ok := mp.Get(); ok {
		provider = p
	}

	executors := make(map[string]failsafe.Executor[any], len(m.config.CodePolicies)+len(m.config.Policies))

	for name, policies := range m.config.CodePolicies {
		if len(policies) == 0 {
			return nil, oops.Errorf("resilience policy %q defines no primitives", name)
		}
		executors[name] = failsafe.With(policies...)
	}
	pm := newPolicyMetrics(m.Name(), provider)
	for name, pc := range m.config.Policies {
		built, limiter, err := pc.buildWithMetrics(name, pm)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to build resilience policy %q", name)
		}
		executors[name] = failsafe.With(built...)
		if limiter != nil {
			if err := pm.registerLimiterGauges(name, limiter); err != nil {
				return nil, oops.Wrapf(err, "failed to register limiter gauges for %q", name)
			}
		}
	}

	m.registry = &Registry{executors: executors}

	return m.registry, nil
}

// Shutdown is a no-op for the resilience policy module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
