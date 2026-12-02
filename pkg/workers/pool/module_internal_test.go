package pool

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

func TestLoadConfig_ReadsPoolDefinitions(t *testing.T) {
	t.Parallel()
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.workers.pool.default.pools.emails.workers":    4,
		"modules.workers.pool.default.pools.emails.queue_size": 256,
	}, "."), nil))

	m := NewModule()
	testza.AssertNoError(t, m.LoadConfig(k))

	cfg, ok := m.config.Pools["emails"]
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 4, cfg.Workers)
	testza.AssertEqual(t, 256, *cfg.QueueSize)
}

func TestNewConfig_Defaults(t *testing.T) {
	t.Parallel()
	cfg := NewConfig()

	testza.AssertEqual(t, "default", cfg.Name)
	testza.AssertEqual(t, 0, len(cfg.Pools))
}

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.workers.pool.default.pools.emails.worker": 4,
	}, "."), nil))

	err := NewModule().LoadConfig(k)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.workers.pool.default.pools.emails.worker")
}

func TestValidateConfig_RejectsNegativeSizes(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"workers", "queue_size"} {
		k := koanf.New(".")
		testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
			"modules.workers.pool.default.pools.emails." + key: -1,
		}, "."), nil))

		m := NewModule()
		testza.AssertNoError(t, m.LoadConfig(k))

		err := m.ValidateConfig()
		testza.AssertNotNil(t, err, key)
		testza.AssertContains(t, err.Error(), "modules.workers.pool.default.pools.emails: "+key+" must not be negative")
	}
}

func TestPoolConfig_WithDefaults(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, defaultQueueSize, *PoolConfig{}.WithDefaults().QueueSize)

	// Zero is a real setting (direct handoff), so it must survive.
	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(map[string]any{
		"modules.workers.pool.default.pools.emails.queue_size": 0,
	}, "."), nil))

	m := NewModule()
	testza.AssertNoError(t, m.LoadConfig(k))
	testza.AssertNoError(t, m.ValidateConfig())
	testza.AssertEqual(t, 0, *m.config.Pools["emails"].WithDefaults().QueueSize)
}

func TestValidateConfig_RejectsNegativeDeadline(t *testing.T) {
	t.Parallel()

	err := NewModule(func(c *Config) { c.DefaultDeadline = -1 }).ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.workers.pool.default: default_deadline must not be negative")
}
