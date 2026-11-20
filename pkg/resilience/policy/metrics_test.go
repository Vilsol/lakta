package policy_test

import (
	"context"
	"slices"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestMetrics_InstancesAreDistinctSeries(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	for _, instance := range []string{"a", "b"} {
		h := testkit.NewHarness(t)
		testkit.WithValue[otelmetric.MeterProvider](h, mp)

		base := "modules.resilience.policy." + instance + ".policies.api."
		k := koanf.New(".")
		testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
			base + "bulkhead.max_concurrent":  1,
			base + "adaptive_limiter.min":     1,
			base + "adaptive_limiter.max":     10,
			base + "adaptive_limiter.initial": 10,
		}, "."), nil))

		m := policy.NewModule(policy.WithName(instance))
		testza.AssertNoError(t, m.LoadConfig(k))
		testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

		reg, err := lakta.Invoke[*policy.Registry](h.Ctx())
		testza.AssertNoError(t, err)

		// The outer call holds the only bulkhead permit, so the nested one is shed.
		err = reg.Run(t.Context(), "api", func(ctx context.Context) error {
			testza.AssertErrorIs(t, reg.Run(ctx, "api", func(context.Context) error { return nil }), bulkhead.ErrFull)
			return nil
		})
		testza.AssertNoError(t, err)
	}

	var rm metricdata.ResourceMetrics
	testza.AssertNoError(t, reader.Collect(t.Context(), &rm))

	series := map[string][]string{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			var sets []attribute.Set
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			}
			for _, set := range sets {
				name, _ := set.Value("policy")
				testza.AssertEqual(t, "api", name.AsString())
				instance, _ := set.Value(lakta.InstanceAttribute)
				series[m.Name] = append(series[m.Name], instance.AsString())
			}
		}
	}

	for _, name := range []string{"resilience.shed.total", "resilience.limit", "resilience.inflight"} {
		slices.Sort(series[name])
		testza.AssertEqual(t, []string{"a", "b"}, series[name], name)
	}
}
