package health_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/health"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	healthgo "github.com/hellofresh/health-go/v5"
)

func TestHealthModule_FailingCheckReportsDown(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := health.NewModule(health.WithCheck(healthgo.Config{
		Name:  "failing",
		Check: func(context.Context) error { return errors.New("boom") },
	}))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	instance, err := lakta.Invoke[*healthgo.Health](h.Ctx())
	testza.AssertNil(t, err)

	result := instance.Measure(context.Background())
	testza.AssertEqual(t, healthgo.StatusUnavailable, result.Status)
}

func TestHealthModule_SkipOnErrCheckReportsDegraded(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := health.NewModule(health.WithCheck(healthgo.Config{
		Name:      "degraded",
		SkipOnErr: true,
		Check:     func(context.Context) error { return errors.New("soft fail") },
	}))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	instance, err := lakta.Invoke[*healthgo.Health](h.Ctx())
	testza.AssertNil(t, err)

	result := instance.Measure(context.Background())
	testza.AssertEqual(t, healthgo.StatusPartiallyAvailable, result.Status)
}

func TestHealthModule_ProvidesHealth(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := health.NewModule()

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	instance, err := lakta.Invoke[*healthgo.Health](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, instance)
}

func TestHealthModule_WithComponentName(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := health.NewModule(func(c *health.Config) {
		c.ComponentName = "my-service"
		c.ComponentVersion = "1.0.0"
	})

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	instance, err := lakta.Invoke[*healthgo.Health](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, instance)
}

func TestHealthModule_WithCheck(t *testing.T) {
	t.Parallel()

	checkRan := false
	h := testkit.NewHarness(t)
	m := health.NewModule(health.WithCheck(healthgo.Config{
		Name: "test-check",
		Check: func(ctx context.Context) error {
			checkRan = true
			return nil
		},
	}))

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	instance, err := lakta.Invoke[*healthgo.Health](h.Ctx())
	testza.AssertNil(t, err)

	result := instance.Measure(context.Background())
	testza.AssertTrue(t, checkRan)
	testza.AssertNotNil(t, result)
}

func TestHealthModule_ShutdownNoop(t *testing.T) {
	t.Parallel()

	m := health.NewModule()
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestHealthModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.health.health.default", health.NewModule().ConfigPath())
}

func TestHealthModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", health.NewModule().Name())
	testza.AssertEqual(t, "custom", health.NewModule(health.WithName("custom")).Name())
}

func TestHealthModule_NoKoanfSucceeds(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), health.NewModule()))
}

func TestHealthModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var registries lakta.Instances[*healthgo.Health]

	probe := lakta.Provide(func(instances lakta.Instances[*healthgo.Health]) *struct{} {
		registries = instances
		cancel()
		return &struct{}{}
	})

	err := lakta.NewRuntime(
		// Liveness only: it must stay OK through the shutdown this test ends with.
		health.NewModule(health.WithName("live"), func(c *health.Config) { c.DrainCheck = false }),
		health.NewModule(health.WithName("ready"), health.WithCheck(healthgo.Config{
			Name:  "failing",
			Check: func(context.Context) error { return errors.New("boom") },
		})),
		probe,
	).RunContext(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"live", "ready"}, registries.Names())

	live, err := registries.Get("live")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthgo.StatusOK, live.Measure(context.Background()).Status)

	ready, err := registries.Get("ready")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthgo.StatusUnavailable, ready.Measure(context.Background()).Status)
}

// Every readiness answer is built on the registry, so this is what turns them
// all not-ready when the service starts draining.
func TestHealthModule_LifecycleCheckFailsOnceTheServiceDrains(t *testing.T) {
	t.Parallel()

	var instance *healthgo.Health

	rh := testkit.NewRuntimeHarness(t, health.NewModule(), lakta.Provide(func(h *healthgo.Health) *struct{} {
		instance = h
		return &struct{}{}
	}))

	testza.AssertEqual(t, healthgo.StatusOK, instance.Measure(context.Background()).Status)

	testza.AssertNil(t, rh.Shutdown())

	result := instance.Measure(context.Background())
	testza.AssertEqual(t, healthgo.StatusUnavailable, result.Status)
	testza.AssertContains(t, result.Failures[health.LifecycleCheck], "draining")
}

func TestHealthModule_UnknownConfigKeyFails(t *testing.T) {
	t.Parallel()

	s := testkit.NewSlice(t, health.NewModule()).WithConfig(map[string]any{
		"modules": map[string]any{
			"health": map[string]any{
				"health": map[string]any{
					"default": map[string]any{"component": "my-service"},
				},
			},
		},
	}).Start()

	err := s.Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.health.health.default.component")
}
