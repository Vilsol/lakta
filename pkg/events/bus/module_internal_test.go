package bus

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

func TestLoadConfig_ReadsBufferSize(t *testing.T) {
	t.Parallel()
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.events.bus.default.buffer_size": 7,
	}, "."), nil))

	m := NewModule()
	testza.AssertNoError(t, m.LoadConfig(k))

	testza.AssertEqual(t, 7, m.config.BufferSize)
}

func TestNewConfig_Defaults(t *testing.T) {
	t.Parallel()
	cfg := NewConfig()

	testza.AssertEqual(t, "default", cfg.Name)
	testza.AssertEqual(t, defaultBufferSize, cfg.BufferSize)
}

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.events.bus.default.buffer": 7,
	}, "."), nil))

	err := NewModule().LoadConfig(k)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.events.bus.default.buffer")
}

func TestValidateConfig_BufferSizeAtLeastOne(t *testing.T) {
	t.Parallel()
	testza.AssertNoError(t, NewModule().ValidateConfig())

	for _, size := range []int{0, -1} {
		err := NewModule(func(c *Config) { c.BufferSize = size }).ValidateConfig()
		testza.AssertNotNil(t, err)
		testza.AssertContains(t, err.Error(), "modules.events.bus.default: buffer_size must be at least 1")
	}
}

func TestValidateConfig_RejectsNegativeDeadline(t *testing.T) {
	t.Parallel()

	err := NewModule(func(c *Config) { c.DefaultDeadline = -1 }).ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.events.bus.default: default_deadline must not be negative")
}
