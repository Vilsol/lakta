package policy

import (
	"context"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "github.com/Vilsol/lakta/pkg/resilience/policy"

// policyMetrics holds the shed/hedge counters and the meter used to register
// the per-limiter observable gauges. It no-ops when no MeterProvider is
// configured, since the OTel API yields usable no-op instruments.
type policyMetrics struct {
	meter    metric.Meter
	instance attribute.KeyValue
	shed     metric.Int64Counter // resilience.shed.total{policy,primitive,lakta.instance}
	hedge    metric.Int64Counter // resilience.hedge.total{policy,lakta.instance}
}

// newPolicyMetrics creates the counters off mp; on error the OTel API yields
// usable no-op instruments, so the error is ignored (matches query_metrics.go).
func newPolicyMetrics(instance string, mp metric.MeterProvider) *policyMetrics {
	meter := mp.Meter(meterName)
	shed, _ := meter.Int64Counter(
		"resilience.shed.total",
		metric.WithDescription("Executions shed by a resilience load-shedding primitive."),
	)
	hedge, _ := meter.Int64Counter(
		"resilience.hedge.total",
		metric.WithDescription("Hedged execution attempts started by a resilience policy."),
	)
	return &policyMetrics{
		meter:    meter,
		instance: attribute.String(lakta.InstanceAttribute, instance),
		shed:     shed,
		hedge:    hedge,
	}
}

// onShed returns a listener that increments resilience.shed.total for
// (policy, primitive). Returns nil when pm is nil so builders skip wiring.
func (pm *policyMetrics) onShed(policy, primitive string) func(failsafe.ExecutionEvent[any]) {
	if pm == nil {
		return nil
	}
	attrs := metric.WithAttributes(
		attribute.String("policy", policy),
		attribute.String("primitive", primitive),
		pm.instance,
	)
	return func(event failsafe.ExecutionEvent[any]) {
		pm.shed.Add(event.Context(), 1, attrs)
	}
}

// onHedge returns a listener that increments resilience.hedge.total for policy.
// Returns nil when pm is nil so builders skip wiring.
func (pm *policyMetrics) onHedge(policy string) func(failsafe.ExecutionEvent[any]) {
	if pm == nil {
		return nil
	}
	attrs := metric.WithAttributes(attribute.String("policy", policy), pm.instance)
	return func(event failsafe.ExecutionEvent[any]) {
		pm.hedge.Add(event.Context(), 1, attrs)
	}
}

// registerLimiterGauges registers resilience.limit{policy,lakta.instance} and
// resilience.inflight{policy,lakta.instance} as Int64 observable gauges reading
// m.Limit() and m.Inflight(). Called once per adaptive limiter during Init.
//
// The callback is registered on the meter instead of passed at creation: the
// SDK drops creation-time callbacks for an instrument that already exists, so
// only the first limiter (across policies and instances) would be observed.
func (pm *policyMetrics) registerLimiterGauges(policy string, m adaptivelimiter.Metrics) error {
	attrs := metric.WithAttributes(attribute.String("policy", policy), pm.instance)

	limit, err := pm.meter.Int64ObservableGauge(
		"resilience.limit",
		metric.WithDescription("Current concurrency limit of an adaptive limiter."),
	)
	if err != nil {
		return err //nolint:wrapcheck // otel registration error surfaced to the caller for wrapping
	}

	inflight, err := pm.meter.Int64ObservableGauge(
		"resilience.inflight",
		metric.WithDescription("Current inflight executions tracked by an adaptive limiter."),
	)
	if err != nil {
		return err //nolint:wrapcheck // otel registration error surfaced to the caller for wrapping
	}

	_, err = pm.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(limit, int64(m.Limit()), attrs)
		o.ObserveInt64(inflight, int64(m.Inflight()), attrs)
		return nil
	}, limit, inflight)

	return err //nolint:wrapcheck // otel registration error surfaced to the caller for wrapping
}
