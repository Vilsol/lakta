package memory_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/cache"
	"github.com/Vilsol/lakta/pkg/cache/memory"
)

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()

	err := memory.NewModule().LoadConfig(loadKoanf(t, map[string]any{prefix + "users.max_entries": 10}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), prefix+"users.max_entries")
}

func TestValidateConfig_RejectsNegativeSizing(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]any{"max_size": -1, "ttl": "-1s", "ttl_access": "-1s"} {
		m := memory.NewModule()
		testza.AssertNoError(t, m.LoadConfig(loadKoanf(t, map[string]any{prefix + "users." + key: value})))

		err := m.ValidateConfig()
		testza.AssertNotNil(t, err, key)
		testza.AssertContains(t, err.Error(), prefix+"users: "+key+" must not be negative")
	}

	m := memory.NewModule()
	testza.AssertNoError(t, m.LoadConfig(loadKoanf(t, map[string]any{prefix + "users.max_size": 0, prefix + "users.ttl": "1m"})))
	testza.AssertNoError(t, m.ValidateConfig())
}

func TestReload_InvalidConfigKeepsPrevious(t *testing.T) {
	t.Parallel()

	reg, m, _ := setup(t, map[string]any{prefix + "r.max_size": 100})
	c, err := cache.Named[string, int](reg, "r")
	testza.AssertNoError(t, err)
	c.Set("k", 1)

	m.OnReload(loadKoanf(t, map[string]any{prefix + "r.max_size": -5}))

	v, ok := c.Get("k")
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 1, v)
}
