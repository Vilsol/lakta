package pgx

import (
	"testing"
	"testing/fstest"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const (
	keyLogLevel   = "log_level"
	keyMigrations = "migrations"
	keyLock       = "lock"
)

func pgxKoanf(t *testing.T, section map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{
			"db": map[string]any{
				moduleType: map[string]any{"default": section},
			},
		},
	}), nil))

	return k
}

func TestLoadConfig_UnknownKeyFails(t *testing.T) {
	t.Parallel()

	err := NewModule().LoadConfig(pgxKoanf(t, map[string]any{"max_open_cons": 5}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.db.pgx.default.max_open_cons")
}

func TestValidateConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		section map[string]any
		wantErr string
	}{
		{"defaults need no dsn", map[string]any{}, ""},
		{"warning level", map[string]any{keyLogLevel: lvlWarning}, ""},
		{"lock none", map[string]any{keyMigrations: map[string]any{keyLock: lvlNone}}, ""},
		{"unknown level", map[string]any{keyLogLevel: "verbose"}, "log_level must be one of"},
		{"empty level", map[string]any{keyLogLevel: ""}, "log_level must not be empty"},
		{"no connections", map[string]any{"max_open_conns": 0}, "max_open_conns must be at least 1"},
		{"unknown lock", map[string]any{keyMigrations: map[string]any{keyLock: "table"}}, "migrations.lock must be one of"},
		{"empty lock", map[string]any{keyMigrations: map[string]any{keyLock: ""}}, "lock must not be empty"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			m := NewModule()
			testza.AssertNil(t, m.LoadConfig(pgxKoanf(t, c.section)))

			err := m.ValidateConfig()
			if c.wantErr == "" {
				testza.AssertNil(t, err)
				return
			}

			testza.AssertNotNil(t, err)
			testza.AssertContains(t, err.Error(), c.wantErr)
		})
	}
}

func TestRunMigrations_ValidatesHandBuiltConfig(t *testing.T) {
	t.Parallel()

	cfg := NewConfig(func(c *Config) { c.Migrations.Lock = "table" })

	err := RunMigrations(t.Context(), &cfg, fstest.MapFS{})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "migrations.lock must be one of")
}

func TestNewPoolConfig_EmptyDSNReadsPGEnvironment(t *testing.T) {
	// Not parallel — t.Setenv requires sequential execution.
	t.Setenv("PGHOST", "pghost.test")
	t.Setenv("PGDATABASE", "fromenv")

	c := NewConfig()

	pc, err := c.NewPoolConfig()
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "pghost.test", pc.ConnConfig.Host)
	testza.AssertEqual(t, "fromenv", pc.ConnConfig.Database)
}

func TestNewDefaultConfig_MigrationDefaults(t *testing.T) {
	t.Parallel()

	c := NewDefaultConfig()
	testza.AssertEqual(t, "schema_migrations", c.Migrations.Table)
	testza.AssertEqual(t, keyMigrations, c.Migrations.Dir)
	testza.AssertEqual(t, lockAdvisory, c.Migrations.Lock)
	testza.AssertFalse(t, c.Migrations.RunOnStart)
}
