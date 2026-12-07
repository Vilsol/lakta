package memory_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/cache"
	"github.com/Vilsol/lakta/pkg/cache/memory"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/slox"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const prefix = "modules.cache.memory.default.caches."

func loadKoanf(t *testing.T, data map[string]any) *koanf.Koanf {
	t.Helper()
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(data, "."), nil))
	return k
}

func setup(t *testing.T, data map[string]any, options ...memory.Option) (*cache.Registry, *memory.Module, *logSpy) {
	t.Helper()
	reg, m, spy, _ := setupWith(t, data, nil, options...)
	return reg, m, spy
}

func setupWith(
	t *testing.T,
	data map[string]any,
	mp otelmetric.MeterProvider,
	options ...memory.Option,
) (*cache.Registry, *memory.Module, *logSpy, context.Context) {
	t.Helper()
	h := testkit.NewHarness(t)
	if mp != nil {
		testkit.WithValue[otelmetric.MeterProvider](h, mp)
	}
	spy := newLogSpy()
	ctx := slox.Into(h.Ctx(), slog.New(spy))

	m := memory.NewModule(options...)
	testza.AssertNoError(t, m.LoadConfig(loadKoanf(t, data)))
	testza.AssertNoError(t, lakta.InitModule(ctx, m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	reg, err := lakta.Invoke[*cache.Registry](h.Ctx())
	testza.AssertNoError(t, err)

	return reg, m, spy, ctx
}

func TestModule_ConfigPath(t *testing.T) {
	t.Parallel()
	testza.AssertEqual(t, "modules.cache.memory.default", memory.NewModule().ConfigPath())
	testza.AssertEqual(t, "modules.cache.memory.custom", memory.NewModule(memory.WithName("custom")).ConfigPath())
}

func TestNamed_TypeIdentityGuard(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{prefix + "sessions.max_size": 100})

	c1, err := cache.Named[string, int](reg, "sessions")
	testza.AssertNoError(t, err)

	_, err = cache.Named[string, string](reg, "sessions")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "string, int")
	testza.AssertContains(t, err.Error(), "string, string")

	c2, err := cache.Named[string, int](reg, "sessions")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, c1, c2)
}

func TestNamed_UnknownDiagnostic(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{prefix + "sessions.max_size": 10})

	_, err := cache.Named[string, int](reg, "missing")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "not registered")
	testza.AssertContains(t, err.Error(), "sessions")
}

func TestModule_WithCacheCodeOption(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{}, memory.WithCache("code", memory.Spec{MaxSize: 10}))

	c, err := cache.Named[string, int](reg, "code")
	testza.AssertNoError(t, err)
	c.Set("a", 1)
	v, ok := c.Get("a")
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 1, v)
}

func TestGetOrLoad_SingleflightCoalesces(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{prefix + "sf.max_size": 1000})

	c, err := cache.Named[string, int](reg, "sf")
	testza.AssertNoError(t, err)

	const n = 32
	var calls atomic.Int64
	load := func(_ context.Context, _ string) (int, error) { //nolint:unparam // signature must match cache.Loader
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return 7, nil
	}

	var wg sync.WaitGroup
	results := make([]int, n)
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			v, err := c.GetOrLoad(t.Context(), "key", load)
			testza.AssertNoError(t, err)
			results[i] = v
		})
	}
	close(start)
	wg.Wait()

	testza.AssertEqual(t, int64(1), calls.Load())
	for _, v := range results {
		testza.AssertEqual(t, 7, v)
	}
}

func TestTTL_WriteExpiry(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{
		prefix + "ttl.max_size": 100,
		prefix + "ttl.ttl":      "60ms",
	})

	c, err := cache.Named[string, int](reg, "ttl")
	testza.AssertNoError(t, err)

	c.Set("a", 1)
	v, ok := c.Get("a")
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 1, v)

	time.Sleep(120 * time.Millisecond)
	_, ok = c.Get("a")
	testza.AssertFalse(t, ok)
}

func TestTTLAccess_ResetsOnGet(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{
		prefix + "acc.max_size":   100,
		prefix + "acc.ttl_access": "80ms",
	})

	c, err := cache.Named[string, int](reg, "acc")
	testza.AssertNoError(t, err)

	c.Set("a", 1)
	// Keep accessing within the window; access resets the expiry.
	for range 3 {
		time.Sleep(40 * time.Millisecond)
		_, ok := c.Get("a")
		testza.AssertTrue(t, ok)
	}

	time.Sleep(160 * time.Millisecond)
	_, ok := c.Get("a")
	testza.AssertFalse(t, ok)
}

func TestNoMeter_StillWorks(t *testing.T) {
	t.Parallel()
	reg, _, _ := setup(t, map[string]any{
		prefix + "nm.max_size":     100,
		prefix + "nm.record_stats": true,
	})

	c, err := cache.Named[string, int](reg, "nm")
	testza.AssertNoError(t, err)

	v, err := c.GetOrLoad(t.Context(), "a", func(context.Context, string) (int, error) { return 9, nil })
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, 9, v)

	v, ok := c.Get("a")
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 9, v)
}

// Without a provider in DI the cache reports where every other lakta module
// does, to the process-wide provider, and not nowhere.
//
//nolint:paralleltest // installs the process-wide meter provider
func TestMetrics_GoToTheGlobalProviderWithoutOneInDI(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(previous) })

	reg, _, _, ctx := setupWith(t, map[string]any{
		prefix + "fallback.max_size":     100,
		prefix + "fallback.record_stats": true,
	}, nil)

	c, err := cache.Named[string, int](reg, "fallback")
	testza.AssertNoError(t, err)
	_, err = c.GetOrLoad(ctx, "k", func(context.Context, string) (int, error) { return 1, nil })
	testza.AssertNoError(t, err)

	var rm metricdata.ResourceMetrics
	testza.AssertNoError(t, reader.Collect(t.Context(), &rm))

	var misses int64

	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			data, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != "cache_misses_total" || !ok {
				continue
			}
			for _, dp := range data.DataPoints {
				if name, _ := dp.Attributes.Value("cache"); name.AsString() == "fallback" {
					misses += dp.Value
				}
			}
		}
	}

	testza.AssertEqual(t, int64(1), misses)
}

func TestMetrics_InstancesAreDistinctSeries(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	for _, instance := range []string{"a", "b"} {
		reg, _, _, ctx := setupWith(t, map[string]any{
			"modules.cache.memory." + instance + ".caches.users.max_size":     100,
			"modules.cache.memory." + instance + ".caches.users.record_stats": true,
		}, mp, memory.WithName(instance))

		c, err := cache.Named[string, int](reg, "users")
		testza.AssertNoError(t, err)
		_, err = c.GetOrLoad(ctx, "k", func(context.Context, string) (int, error) { return 1, nil })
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
				name, _ := set.Value("cache")
				testza.AssertEqual(t, "users", name.AsString())
				instance, _ := set.Value(lakta.InstanceAttribute)
				series[m.Name] = append(series[m.Name], instance.AsString())
			}
		}
	}

	slices.Sort(series["cache_misses_total"])
	slices.Sort(series["cache_size"])
	testza.AssertEqual(t, []string{"a", "b"}, series["cache_misses_total"])
	testza.AssertEqual(t, []string{"a", "b"}, series["cache_size"])
}

func TestReload_TTLChangeRebuildsAndWarns(t *testing.T) {
	t.Parallel()
	reg, m, spy := setup(t, map[string]any{
		prefix + "r.max_size": 100,
		prefix + "r.ttl":      "1h",
	})

	c, err := cache.Named[string, int](reg, "r")
	testza.AssertNoError(t, err)
	c.Set("a", 1)
	_, ok := c.Get("a")
	testza.AssertTrue(t, ok)

	m.OnReload(loadKoanf(t, map[string]any{
		prefix + "r.max_size": 100,
		prefix + "r.ttl":      "2h",
	}))

	_, ok = c.Get("a")
	testza.AssertFalse(t, ok) // rebuilt -> entries dropped
	testza.AssertTrue(t, spy.contains("dropped"))
}

func TestReload_MaxSizeChangeKeepsEntries(t *testing.T) {
	t.Parallel()
	reg, m, spy := setup(t, map[string]any{prefix + "r.max_size": 100})

	c, err := cache.Named[string, int](reg, "r")
	testza.AssertNoError(t, err)
	c.Set("a", 1)

	m.OnReload(loadKoanf(t, map[string]any{prefix + "r.max_size": 500}))

	v, ok := c.Get("a")
	testza.AssertTrue(t, ok) // live resize -> no entry loss
	testza.AssertEqual(t, 1, v)
	testza.AssertFalse(t, spy.contains("dropped"))
}

func TestReload_BoundingAnUnboundedCacheTakesEffect(t *testing.T) {
	t.Parallel()
	reg, m, _ := setup(t, map[string]any{prefix + "r.ttl": "1h"})

	c, err := cache.Named[int, int](reg, "r")
	testza.AssertNoError(t, err)

	m.OnReload(loadKoanf(t, map[string]any{prefix + "r.ttl": "1h", prefix + "r.max_size": 2}))

	for i := range 500 {
		c.Set(i, i)
	}

	deadline := time.Now().Add(2 * time.Second)
	for c.Stats().Size > 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	testza.AssertTrue(t, c.Stats().Size <= 2)
}

func TestReload_KeepsCachesDeclaredInCode(t *testing.T) {
	t.Parallel()

	const (
		declared = "declared"
		added    = "added"
	)

	reg, m, _ := setup(t, map[string]any{},
		func(c *memory.Config) { c.Caches = map[string]memory.Spec{declared: {MaxSize: 10}} },
		memory.WithCache("registered", memory.Spec{MaxSize: 10}),
	)

	m.OnReload(loadKoanf(t, map[string]any{prefix + added + ".max_size": 10}))

	for _, name := range []string{declared, "registered", added} {
		_, err := cache.Named[string, int](reg, name)
		testza.AssertNoError(t, err, name)
	}

	// A cache that only the reloaded config declared goes away with it.
	m.OnReload(loadKoanf(t, map[string]any{}))

	_, err := cache.Named[string, int](reg, added)
	testza.AssertNotNil(t, err)
	_, err = cache.Named[string, int](reg, declared)
	testza.AssertNoError(t, err)
}

func TestShutdown_StopsCaches(t *testing.T) {
	t.Parallel()
	reg, m, _ := setup(t, map[string]any{prefix + "a.max_size": 10, prefix + "b.max_size": 10})

	_, err := cache.Named[string, int](reg, "a")
	testza.AssertNoError(t, err)
	_, err = cache.Named[string, int](reg, "b")
	testza.AssertNoError(t, err)

	testza.AssertNoError(t, m.Shutdown(t.Context()))
}

type logSpy struct {
	mu   sync.Mutex
	msgs []string
}

func newLogSpy() *logSpy { return &logSpy{} }

func (s *logSpy) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSpy) Handle(_ context.Context, r slog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, r.Message)
	return nil
}

func (s *logSpy) WithAttrs([]slog.Attr) slog.Handler { return s }

func (s *logSpy) WithGroup(string) slog.Handler { return s }

func (s *logSpy) contains(sub string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

func TestModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var names []string

	err := lakta.NewRuntime(
		memory.NewModule(memory.WithName("hot")),
		memory.NewModule(memory.WithName("cold")),
		lakta.Provide(func(instances lakta.Instances[*cache.Registry]) {
			names = instances.Names()
			cancel()
		}),
	).RunContext(ctx)

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, []string{"cold", "hot"}, names)
}
