package slog

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

var (
	_ lakta.Module        = (*Module)(nil)
	_ lakta.Configurable  = (*Module)(nil)
	_ lakta.HotReloadable = (*Module)(nil)
)

const (
	keyModules  = "modules"
	keyLogging  = "logging"
	keySlog     = "slog"
	keyDefault  = "default"
	keyLevel    = "level"
	keyLevels   = "levels"
	laktaModule = "github.com/Vilsol/lakta"

	// levelUnknown is a level name the parser does not know.
	levelUnknown = "loud"
)

func withRecordingHandler(h *testkit.Harness) *testkit.Harness {
	rh := &recordingHandler{}
	return testkit.WithValue[slog.Handler](h, rh)
}

func TestSlogModule_NewModuleDoesNotHang(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	go func() {
		_ = NewModule()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("NewModule() did not return within 1 second")
	}
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_InitProvidesLogger(t *testing.T) {
	h := testkit.NewHarness(t)
	h = withRecordingHandler(h)

	m := NewModule()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	logger, err := lakta.Invoke[*slog.Logger](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, logger)
}

func TestSlogModule_InitWithoutHandlerFails(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t) // no slog.Handler in DI
	m := NewModule()

	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "handler module")
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_InitWithoutKoanfSucceeds(t *testing.T) {
	h := testkit.NewHarness(t) // no koanf in DI
	h = withRecordingHandler(h)

	m := NewModule()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_DefaultLevelFiltersDebug(t *testing.T) {
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t)
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	// Default level is info; debug records must not reach the upstream handler.
	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	rec := slog.NewRecord(time.Now(), slog.LevelDebug, "debug msg", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec))
	testza.AssertEqual(t, 0, len(upstream.records))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ConfigLevelFromKoanf(t *testing.T) {
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{
						keyLevel: levelDebug,
					},
				},
			},
		},
	})
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	rec := slog.NewRecord(time.Now(), slog.LevelDebug, "debug msg", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec))
	testza.AssertEqual(t, 1, len(upstream.records))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ReloadUpdatesLevel(t *testing.T) {
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{keyLevel: levelInfo},
				},
			},
		},
	})
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	// Reload with level=error; after this, info records should be dropped.
	newK := koanf.New(".")
	testza.AssertNil(t, newK.Load(testkit.MapProvider(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{keyLevel: levelError},
				},
			},
		},
	}), nil))
	m.OnReload(newK)

	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	rec := slog.NewRecord(time.Now(), slog.LevelInfo, "info msg", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec))
	testza.AssertEqual(t, 0, len(upstream.records))
}

func TestSlogModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.logging.slog.default", NewModule().ConfigPath())
	testza.AssertEqual(t, "modules.logging.slog.audit", NewModule(WithName("audit")).ConfigPath())
}

func TestSlogModule_LoadConfigFromHarness(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{keyLevel: levelWarn},
				},
			},
		},
	})

	m := NewModule()
	k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertEqual(t, levelWarn, m.config.Level)
}

func TestSlogModule_ShutdownNoop(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ValidateLevelPrefixes_KnownPrefix(t *testing.T) {
	// A known module prefix (this module itself) — must not warn or fail.
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{
						keyLevel: levelInfo,
						keyLevels: map[string]any{
							laktaModule: levelDebug,
						},
					},
				},
			},
		},
	})
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ValidateLevelPrefixes_UnknownPrefix(t *testing.T) {
	// An unknown prefix — Init still succeeds, only a warning is logged.
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{
						keyLevel: levelInfo,
						keyLevels: map[string]any{
							"github.com/nonexistent/totally/unknown/pkg": levelDebug,
						},
					},
				},
			},
		},
	})
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNil(t, m.LoadConfig(k))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
}

func slogKoanf(t *testing.T, section map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{keyDefault: section},
			},
		},
	}), nil))

	return k
}

func TestSlogModule_UnknownConfigKeyFails(t *testing.T) {
	t.Parallel()

	err := NewModule().LoadConfig(slogKoanf(t, map[string]any{"lvl": levelDebug}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.logging.slog.default.lvl")
}

func TestSlogModule_ValidateConfig(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		section map[string]any
		wantErr string
	}{
		{"defaults", map[string]any{}, ""},
		{"warning level", map[string]any{keyLevel: levelWarning}, ""},
		{"package levels", map[string]any{keyLevels: map[string]any{"pkg/a": levelError}}, ""},
		{"unknown level", map[string]any{keyLevel: levelUnknown}, "level must be one of"},
		{"empty level", map[string]any{keyLevel: ""}, "level must not be empty"},
		{"unknown package level", map[string]any{keyLevels: map[string]any{"pkg/a": levelUnknown}}, "levels.pkg/a"},
		{"unknown format", map[string]any{"format": "xml"}, "format must be one of"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			m := NewModule()
			testza.AssertNil(t, m.LoadConfig(slogKoanf(t, c.section)))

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

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_InitRejectsUnknownLevel(t *testing.T) {
	h := withRecordingHandler(testkit.NewHarness(t))

	m := NewModule(func(c *Config) { c.Level = levelUnknown })
	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), levelUnknown)
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ReloadWithUnknownLevelKeepsLevels(t *testing.T) {
	h := withRecordingHandler(testkit.NewHarness(t))

	m := NewModule(func(c *Config) { c.Level = levelError })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	m.OnReload(slogKoanf(t, map[string]any{keyLevel: levelUnknown}))
	testza.AssertEqual(t, slog.LevelError, m.Level())
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_ReloadKeepsLevelsSetInCode(t *testing.T) {
	h := withRecordingHandler(testkit.NewHarness(t))

	m := NewModule(func(c *Config) {
		c.Level = levelError
		c.Levels = map[string]string{laktaModule: levelDebug}
	})
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	// A reload that says nothing about the levels must not reset them to the defaults.
	m.OnReload(slogKoanf(t, map[string]any{"service": "api"}))
	testza.AssertEqual(t, slog.LevelError, m.Level())
	testza.AssertEqual(t, map[string]slog.Level{laktaModule: slog.LevelDebug}, m.config.levelsParsed)

	// A config value still wins, and removing it gives the code-set one back.
	m.OnReload(slogKoanf(t, map[string]any{keyLevel: levelWarn}))
	testza.AssertEqual(t, slog.LevelWarn, m.Level())

	m.OnReload(koanf.New("."))
	testza.AssertEqual(t, slog.LevelError, m.Level())
}

func TestSlogModule_TimeFormatCanBeEmptied(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(slogKoanf(t, map[string]any{"time_format": ""})))
	testza.AssertEqual(t, "", m.config.TimeFormat)
	testza.AssertNil(t, m.ValidateConfig())
}
