package temporal_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/testkit"
	pkgtemporal "github.com/Vilsol/lakta/pkg/workflows/temporal"
	"github.com/knadh/koanf/v2"
)

func TestTemporalModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.workflows.temporal.default", pkgtemporal.NewModule().ConfigPath())
}

func TestTemporalModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", pkgtemporal.NewModule().Name())
	testza.AssertEqual(t, "custom", pkgtemporal.NewModule(pkgtemporal.WithName("custom")).Name())
}

func TestTemporalModule_TaskQueueRequiredOnlyWhileEnabled(t *testing.T) {
	t.Parallel()

	err := pkgtemporal.NewModule().ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.workflows.temporal.default: task_queue is required while the worker is enabled")

	testza.AssertNoError(t, pkgtemporal.NewModule(func(c *pkgtemporal.Config) { c.TaskQueue = "orders" }).ValidateConfig())
	testza.AssertNoError(t, pkgtemporal.NewModule(func(c *pkgtemporal.Config) { c.Enabled = false }).ValidateConfig())
}

func TestTemporalModule_LoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"workflows": map[string]any{"temporal": map[string]any{"default": map[string]any{"taskqueue": "orders"}}}},
	}), nil))

	err := pkgtemporal.NewModule().LoadConfig(k)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.workflows.temporal.default.taskqueue")
}

func TestTemporalModule_DefaultsVisibleAndOverridable(t *testing.T) {
	t.Parallel()

	cfg := pkgtemporal.NewDefaultConfig()
	testza.AssertEqual(t, "localhost:7233", cfg.Target)
	testza.AssertEqual(t, "default", cfg.Namespace)
	testza.AssertTrue(t, cfg.Enabled)

	testza.AssertFalse(t, pkgtemporal.NewConfig(func(c *pkgtemporal.Config) { c.Enabled = false }).Enabled)
}
