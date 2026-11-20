package pgx

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/jackc/pgx/v5/tracelog"
	"github.com/knadh/koanf/v2"
)

func TestParseLogLevel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		level string
		want  tracelog.LogLevel
	}{
		{lvlTrace, tracelog.LogLevelTrace},
		{lvlDebug, tracelog.LogLevelDebug},
		{lvlInfo, tracelog.LogLevelInfo},
		{lvlWarn, tracelog.LogLevelWarn},
		{lvlWarning, tracelog.LogLevelWarn},
		{lvlError, tracelog.LogLevelError},
		{lvlNone, tracelog.LogLevelNone},
	}

	for _, c := range cases {
		t.Run(c.level, func(t *testing.T) {
			t.Parallel()
			cfg := Config{LogLevel: c.level}
			got, err := cfg.ParseLogLevel()
			testza.AssertNoError(t, err)
			testza.AssertEqual(t, c.want, got)
		})
	}
}

func TestParseLogLevel_UnknownIsAnError(t *testing.T) {
	t.Parallel()

	for _, level := range []string{"bogus", "WARN", ""} {
		cfg := Config{LogLevel: level}
		_, err := cfg.ParseLogLevel()
		testza.AssertNotNil(t, err, level)
	}
}

func TestNewPoolConfig_AppliesConnCounts(t *testing.T) {
	t.Parallel()

	c := NewConfig(func(c *Config) {
		c.DSN = testDSN
		c.MaxOpenConns = 42
		c.MinConns = 7
	})

	pc, err := c.NewPoolConfig()
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, int32(42), pc.MaxConns)
	testza.AssertEqual(t, int32(7), pc.MinConns)
}

func TestNewPoolConfig_InvalidDSN(t *testing.T) {
	t.Parallel()

	c := NewConfig(func(c *Config) { c.DSN = "://not a valid dsn" })

	pc, err := c.NewPoolConfig()
	testza.AssertNotNil(t, err)
	testza.AssertNil(t, pc)
}

func TestLoadConfig_DecodesValues(t *testing.T) {
	t.Parallel()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{
			"db": map[string]any{
				"pgx": map[string]any{
					"default": map[string]any{
						"dsn":               testDSN,
						"max_open_conns":    25,
						"min_conns":         3,
						"log_level":         "warn",
						"max_conn_lifetime": "2h",
					},
				},
			},
		},
	}), nil))

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertNil(t, lakta.InitModule(lakta.NewContext(t.Context()), m))

	testza.AssertEqual(t, testDSN, m.config.DSN)
	testza.AssertEqual(t, int32(25), m.config.MaxOpenConns)
	testza.AssertEqual(t, int32(3), m.config.MinConns)
	testza.AssertEqual(t, "warn", m.config.LogLevel)
	testza.AssertEqual(t, 2*time.Hour, m.config.MaxConnLifetime)
	testza.AssertEqual(t, tracelog.LogLevelWarn, m.config.GetLogLevel())
}
