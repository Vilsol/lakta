package tint

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
)

func TestNative_ReachesTintOptions(t *testing.T) {
	t.Parallel()

	// AddSource is the module's default for a tint field it has no key for.
	testza.AssertTrue(t, NewModule().config.TintOptions().AddSource)
	testza.AssertFalse(t, NewModule().config.TintOptions().NoColor)

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(tintKoanf(t, map[string]any{
		keyTimeFormat:    time.Kitchen,
		config.NativeKey: map[string]any{"add_source": false, "no_color": true},
	})))

	opts := m.config.TintOptions()
	testza.AssertFalse(t, opts.AddSource)
	testza.AssertTrue(t, opts.NoColor)
	// The module's own key and the level it owns are applied on top.
	testza.AssertEqual(t, time.Kitchen, opts.TimeFormat)
	testza.AssertNotNil(t, opts.Level)
}

func TestNative_ReservedFieldsExistInTintOptions(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	err := NewModule().LoadConfig(tintKoanf(t, map[string]any{config.NativeKey: map[string]any{"no_colour": true}}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key modules.logging.tint.default.native.no_colour (did you mean "no_color"?)`)

	err = NewModule().LoadConfig(tintKoanf(t, map[string]any{config.NativeKey: map[string]any{keyTimeFormat: time.Kitchen}}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.logging.tint.default.time_format")
}
