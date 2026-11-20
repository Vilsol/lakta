package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/v2"
)

var _ lakta.Module = (*Module)(nil)

func setupModuleCtx(t *testing.T) context.Context {
	t.Helper()
	return lakta.NewContext(context.Background())
}

func TestConfigModule_ProvidesKoanf(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, k)
}

func TestConfigModule_ProvidesReloadNotifier(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	n, err := lakta.Invoke[ReloadNotifier](ctx)
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, n)
}

func TestConfigModule_EnvVarOverride(t *testing.T) {
	// Not parallel — t.Setenv requires sequential execution.
	t.Setenv("LAKTATEST_FOO", "bar")

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"), WithEnvPrefix("LAKTATEST_"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "bar", k.String("foo"))
}

func TestConfigModule_EnvVarSnakeCaseField(t *testing.T) {
	// Not parallel — t.Setenv requires sequential execution.
	// Double underscore separates path segments; single underscore is literal,
	// so the snake_case leaf "max_open_conns" survives intact.
	t.Setenv("LAKTATESTSNAKE_MODULES__APP__MAX_OPEN_CONNS", "50")

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"), WithEnvPrefix("LAKTATESTSNAKE_"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "50", k.String("modules.app.max_open_conns"))
	testza.AssertFalse(t, k.Exists("modules.app.max.open.conns"))
}

func TestConfigModule_CLIFlagOverride(t *testing.T) {
	// Not parallel — uses t.Setenv to pre-seed a koanf key so CLI can override it.
	// (pflag only overrides keys it has registered; env var pre-population registers the key.)
	// Double underscore -> path separator, so SOME__KEY registers koanf key "some.key".
	t.Setenv("LAKTATESTCLI_SOME__KEY", "initial")

	ctx := setupModuleCtx(t)
	m := NewModule(
		WithConfigDirs("/nonexistent"),
		WithEnvPrefix("LAKTATESTCLI_"),
		WithArgs([]string{"--some.key=override"}),
	)

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "override", k.String("some.key"))
}

func TestConfigModule_NoConfigFilesOK(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent/path/that/does/not/exist"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))
}

func TestConfigModule_ReloadFiresCallbacks(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	var received *koanf.Koanf
	m.OnReload(func(k *koanf.Koanf) {
		received = k
	})

	testza.AssertNil(t, m.reload())
	testza.AssertNotNil(t, received)
}

func TestConfigModule_ReloadUpdatesKoanf(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"), WithEnvPrefix("LAKTATESTNOTSET_"))

	testza.AssertNil(t, lakta.InitModule(ctx, m))

	original := m.Koanf()
	testza.AssertNil(t, m.reload())
	reloaded := m.Koanf()

	testza.AssertFalse(t, original == reloaded)
}

func TestConfigModule_Shutdown(t *testing.T) {
	t.Parallel()

	m := NewModule(WithConfigDirs("/nonexistent"))
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestConfigModule_IsConfigModule(t *testing.T) {
	t.Parallel()

	m := NewModule()
	m.IsConfigModule() // marker method — must not panic
}

func TestNewDefaultConfig(t *testing.T) {
	t.Parallel()

	cfg := NewDefaultConfig()
	testza.AssertEqual(t, defaultEnvPrefix, cfg.EnvPrefix)
	testza.AssertEqual(t, defaultConfigName, cfg.ConfigName)
	testza.AssertNotNil(t, cfg.ConfigDirs)
}

func TestWithConfigName(t *testing.T) {
	t.Parallel()

	cfg := NewConfig(WithConfigName("myapp"))
	testza.AssertEqual(t, "myapp", cfg.ConfigName)
}

func TestParseFlag_ValidFlag(t *testing.T) {
	t.Parallel()

	k, v, ok := parseFlag("--some.key=val")
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, "some.key", k)
	testza.AssertEqual(t, "val", v)
}

func TestParseFlag_NoPrefix(t *testing.T) {
	t.Parallel()

	_, _, ok := parseFlag("some.key=val")
	testza.AssertFalse(t, ok)
}

func TestParseFlag_NoEquals(t *testing.T) {
	t.Parallel()

	_, _, ok := parseFlag("--somekey")
	testza.AssertFalse(t, ok)
}

func TestConfigModule_Provides(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs("/nonexistent"), WithProfile("staging"))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, k == m.Koanf())

	notifier, err := lakta.Invoke[ReloadNotifier](ctx)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, notifier == ReloadNotifier(m))

	self, err := lakta.Invoke[*Module](ctx)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, self == m)

	profile, err := lakta.Invoke[Profile](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, Profile("staging"), profile)
}

func TestUnmarshalKoanf(t *testing.T) {
	t.Parallel()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(mapProvider(map[string]any{
		"app": map[string]any{"port": 8080},
	}), nil))

	type cfg struct {
		Port int `koanf:"port"`
	}
	var c cfg
	testza.AssertNil(t, UnmarshalKoanf(&c, k, "app"))
	testza.AssertEqual(t, 8080, c.Port)
}

func TestConfigModule_LoadsYAMLFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, testConfigFile), []byte("port: 9090\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int64(9090), k.Int64("port"))
}

func TestConfigModule_LoadsJSONFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, "lakta.json"), []byte(`{"host":"localhost"}`), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "localhost", k.String("host"))
}

func TestConfigModule_LoadsTOMLFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, "lakta.toml"), []byte("debug = true\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, k.Bool("debug"))
}

func TestConfigModule_InvalidConfigFileReturnsError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, testConfigFile), []byte(":\tinvalid: yaml: [\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir))
	testza.AssertNotNil(t, lakta.InitModule(ctx, m))
}

func TestConfigModule_Reload_FileGoneReturnsError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, testConfigFile)
	testza.AssertNil(t, os.WriteFile(cfgPath, []byte("x: 1\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	testza.AssertNil(t, os.Remove(cfgPath))
	testza.AssertNotNil(t, m.reload())
}

func TestConfigModule_Reload_WithCLIFlags(t *testing.T) {
	// Not parallel — uses t.Setenv.
	t.Setenv("LAKTATESTFLAGR_KEY", "initial")

	ctx := setupModuleCtx(t)
	m := NewModule(
		WithConfigDirs("/nonexistent"),
		WithEnvPrefix("LAKTATESTFLAGR_"),
		WithArgs([]string{"--key=override"}),
	)
	testza.AssertNil(t, lakta.InitModule(ctx, m))
	testza.AssertNil(t, m.reload())

	testza.AssertEqual(t, "override", m.Koanf().String("key"))
}

func TestConfigModule_CLIFlags_UnknownFlagPath(t *testing.T) {
	t.Parallel()

	ctx := setupModuleCtx(t)
	// Args after "--" are positional and end up in flagSet.Args() as-is.
	// The manual parseFlag loop picks up any --key=value entries from there.
	m := NewModule(
		WithConfigDirs("/nonexistent"),
		WithArgs([]string{"--", "--unregistered.key=injected"}),
	)
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "injected", k.String("unregistered.key"))
}

func TestConfigModule_CLIFlags_IntType(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// YAML parser gives int64 for integer literals, exercising the int64 branch.
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, testConfigFile), []byte("workers: 4\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir), WithArgs([]string{"--workers=8"}))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int64(8), k.Int64("workers"))
}

func TestConfigModule_CLIFlags_BoolType(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testza.AssertNil(t, os.WriteFile(filepath.Join(dir, testConfigFile), []byte("debug: false\n"), 0o600))

	ctx := setupModuleCtx(t)
	m := NewModule(WithConfigDirs(dir), WithArgs([]string{"--debug=true"}))
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	k, err := lakta.Invoke[*koanf.Koanf](ctx)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, k.Bool("debug"))
}

// mapProvider is a minimal koanf.Provider backed by a map, used in tests.
type mapProvider map[string]any

func (m mapProvider) Load() (map[string]any, error) { return m, nil }
func (m mapProvider) ReadBytes() ([]byte, error)    { return nil, nil }
func (m mapProvider) Read() (map[string]any, error) { return m, nil }
