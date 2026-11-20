package actuator

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

func TestConfigUnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{debugCategory: map[string]any{"actuator": map[string]any{
		"default": map[string]any{"enabled": true, "show_value": ShowAlways},
	}}}}

	err := testkit.NewSlice(t, NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.debug.actuator.default.show_value")
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	for want, option := range map[string]Option{
		"show_values must be one of": func(c *Config) { c.ShowValues = "sometimes" },
		"show_values is required":    func(c *Config) { c.ShowValues = "" },
		"redaction patterns":         func(c *Config) { c.RedactPatterns = []string{"("} },
		"host address":               func(c *Config) { c.Host = localhost },
	} {
		err := NewModule(option).ValidateConfig()
		testza.AssertNotNil(t, err, want)
		testza.AssertContains(t, err.Error(), want)
	}

	testza.AssertNil(t, NewModule().ValidateConfig())
}

func TestConfigHostUnusedWhenMounted(t *testing.T) {
	t.Parallel()

	act := NewModule(func(c *Config) { c.Host = localhost }, WithMount(fiber.New()))
	testza.AssertNil(t, act.ValidateConfig())
}
