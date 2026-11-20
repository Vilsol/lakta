package config_test

import (
	"errors"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

type strictTLS struct {
	CertFile string `koanf:"cert_file"`
}

type strictCache struct {
	MaxSize int `koanf:"max_size"`
}

type strictConfig struct {
	Name    string                 `koanf:"-"`
	Port    int                    `koanf:"port"`
	Timeout time.Duration          `koanf:"timeout"`
	TLS     strictTLS              `koanf:"tls"`
	Caches  map[string]strictCache `koanf:"caches"`
	Mode    string                 `enum:"fast,safe" koanf:"mode"`
	DSN     string                 `koanf:"dsn"      required:"true"`
}

const certFile = "a.pem"

const (
	keyPort   = "port"
	keyCaches = "caches"
	keyLevel  = "level"
	keyFrom   = "from"
	keyUsers  = "users"

	levelInfo    = "info"
	testCategory = "cat"
	testKind     = "kind"
)

var errStrictRule = errors.New("port and tls.cert_file cannot both be set")

func (c *strictConfig) Validate() error {
	if c.Port != 0 && c.TLS.CertFile != "" {
		return errStrictRule
	}
	return nil
}

func strictKoanf(t *testing.T, data map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(data), nil))

	return k
}

func TestUnmarshalKoanf_LoadsKnownKeys(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, map[string]any{"m": map[string]any{
		keyPort: 9000, "timeout": "5s",
		"tls":     map[string]any{"cert_file": certFile},
		keyCaches: map[string]any{keyUsers: map[string]any{"max_size": 10}},
	}})

	var c strictConfig
	testza.AssertNil(t, config.UnmarshalKoanf(&c, k, "m"))
	testza.AssertEqual(t, 9000, c.Port)
	testza.AssertEqual(t, 5*time.Second, c.Timeout)
	testza.AssertEqual(t, 10, c.Caches[keyUsers].MaxSize)
}

func TestUnmarshalKoanf_RejectsUnknownKeysWithSuggestion(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, map[string]any{"m": map[string]any{
		"prot":    9000,
		"tls":     map[string]any{"cert_fil": certFile},
		keyCaches: map[string]any{keyUsers: map[string]any{"max_siz": 10}},
		"zzzzzz":  true,
	}})

	var c strictConfig
	err := config.UnmarshalKoanf(&c, k, "m")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key m.prot (did you mean "port"?)`)
	testza.AssertContains(t, err.Error(), `key m.tls.cert_fil (did you mean "cert_file"?)`)
	testza.AssertContains(t, err.Error(), `key m.caches.users.max_siz (did you mean "max_size"?)`)
	testza.AssertContains(t, err.Error(), "key m.zzzzzz")
	testza.AssertNotContains(t, err.Error(), "m.zzzzzz (did you mean")
}

func TestValidate_ReportsEveryProblem(t *testing.T) {
	t.Parallel()

	err := config.Validate(&strictConfig{Port: 1, Mode: "quick", TLS: strictTLS{CertFile: certFile}}, "m")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "m.dsn is required")
	testza.AssertContains(t, err.Error(), `m.mode must be one of fast, safe, got "quick"`)
	testza.AssertTrue(t, errors.Is(err, errStrictRule))
}

func TestValidate_AcceptsValidAndEmptyEnum(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.Validate(&strictConfig{DSN: "x"}, "m"))
	testza.AssertNil(t, config.Validate(&strictConfig{DSN: "x", Mode: "safe"}, "m"))
}

type reloadBlock struct {
	Size int `koanf:"size"`
}

type reloadConfig struct {
	Name   string                 `koanf:"-"`
	Level  string                 `enum:"debug,info,warn" koanf:"level" reload:"true"`
	Port   int                    `koanf:"port"`
	Caches map[string]reloadBlock `koanf:"caches"         reload:"true"`
	Tags   map[string]string      `koanf:"tags"`
}

// baseSection wraps values as the config block of the test module's default instance.
func baseSection(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	return strictKoanf(t, map[string]any{"modules": map[string]any{testCategory: map[string]any{testKind: map[string]any{keyDefault: values}}}})
}

func TestUnmarshalKoanf_NormalizesEnumCase(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, map[string]any{"m": map[string]any{keyLevel: "WARN"}})

	var c reloadConfig
	testza.AssertNil(t, config.UnmarshalKoanf(&c, k, "m"))
	testza.AssertEqual(t, "warn", c.Level)
	testza.AssertNil(t, config.Validate(&c, "m"))

	// A value that matches nothing is left alone for validation to report.
	k = strictKoanf(t, map[string]any{"m": map[string]any{keyLevel: "LOUD"}})
	testza.AssertNil(t, config.UnmarshalKoanf(&c, k, "m"))
	testza.AssertNotNil(t, config.Validate(&c, "m"))
}

func TestBase_KeepsCodeConfigAndReportsChanges(t *testing.T) {
	t.Parallel()

	cfg := reloadConfig{Level: levelInfo, Port: 1, Tags: map[string]string{keyFrom: "code"}}
	base := config.NewBase(testCategory, testKind, "", &cfg)

	previous := baseSection(t, map[string]any{
		keyLevel: levelInfo, keyPort: 1, keyCaches: map[string]any{keyUsers: map[string]any{"size": 1}}, "tags": map[string]any{keyFrom: "file"},
	})
	testza.AssertNil(t, base.LoadConfig(previous))
	testza.AssertEqual(t, "file", cfg.Tags[keyFrom])

	// Loading must not leak into the recorded code defaults.
	defaults, ok := base.DefaultConfig().(reloadConfig)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, "code", defaults.Tags[keyFrom])
	testza.AssertEqual(t, "code", base.CodeConfig().Tags[keyFrom])

	current := baseSection(t, map[string]any{
		keyLevel: "debug", keyPort: 2, keyCaches: map[string]any{keyUsers: map[string]any{"size": 5}}, "tags": map[string]any{keyFrom: "file"},
	})

	changes := base.ConfigChanges(previous, current)
	testza.AssertEqual(t, []lakta.ConfigChange{
		{Key: "modules.cat.kind.default.caches.users.size", Reloadable: true},
		{Key: "modules.cat.kind.default.level", Reloadable: true},
		{Key: "modules.cat.kind.default.port", Reloadable: false},
	}, changes)
}

func TestBase_ValidateReloadRejectsBadConfigWithoutTouchingLive(t *testing.T) {
	t.Parallel()

	section := func(values map[string]any) *koanf.Koanf { return baseSection(t, values) }

	cfg := reloadConfig{Level: levelInfo}
	base := config.NewBase(testCategory, testKind, "", &cfg)

	testza.AssertNil(t, base.ValidateReload(section(map[string]any{"level": "DEBUG"})))
	testza.AssertNotNil(t, base.ValidateReload(section(map[string]any{"level": "loud"})))
	testza.AssertNotNil(t, base.ValidateReload(section(map[string]any{"levl": "debug"})))

	// Validation works on a copy: the module's config is untouched.
	testza.AssertEqual(t, levelInfo, cfg.Level)
}
