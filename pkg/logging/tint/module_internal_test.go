package tint

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

var (
	_ lakta.Module       = (*Module)(nil)
	_ lakta.Configurable = (*Module)(nil)
	_ lakta.NamedModule  = (*Module)(nil)
)

func TestTintModule_LoadsTimeFormatFromKoanf(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(tintKoanf(t, map[string]any{keyTimeFormat: "15:04:05"})))
	testza.AssertEqual(t, "15:04:05", m.config.TimeFormat)
}

func TestNewConfig_OptionSetsTimeFormat(t *testing.T) {
	t.Parallel()

	cfg := NewConfig(func(c *Config) { c.TimeFormat = "15:04" })
	testza.AssertEqual(t, "15:04", cfg.TimeFormat)
}

func TestNewDefaultConfig_Defaults(t *testing.T) {
	t.Parallel()

	cfg := NewDefaultConfig()
	testza.AssertNotNil(t, cfg.Writer)
	testza.AssertEqual(t, time.RFC3339, cfg.TimeFormat)
}

const keyTimeFormat = "time_format"

func tintKoanf(t *testing.T, section map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{
			"logging": map[string]any{
				"tint": map[string]any{"default": section},
			},
		},
	}), nil))

	return k
}

func TestLoadConfig_UnknownKeyFails(t *testing.T) {
	t.Parallel()

	err := NewModule().LoadConfig(tintKoanf(t, map[string]any{"timeformat": time.Kitchen}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.logging.tint.default.timeformat")
}

// An empty time_format is not replaced by the default: it selects tint's own layout.
func TestLoadConfig_TimeFormatCanBeEmptied(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(tintKoanf(t, map[string]any{keyTimeFormat: ""})))
	testza.AssertEqual(t, "", m.config.TimeFormat)
	testza.AssertEqual(t, "", m.config.TintOptions().TimeFormat)
	testza.AssertNil(t, m.ValidateConfig())
}

func TestTintOptions_Level(t *testing.T) {
	t.Parallel()

	cfg := NewDefaultConfig()
	opts := cfg.TintOptions()
	testza.AssertTrue(t, opts.AddSource)
}
