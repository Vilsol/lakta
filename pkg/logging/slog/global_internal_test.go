package slog

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const (
	instanceApp   = "app"
	instanceAudit = "audit"
)

// markDefault installs a known logger as the slog default, so a test can tell
// whether a module replaced it, and puts the previous default back afterwards.
func markDefault(t *testing.T) *slog.Logger {
	t.Helper()

	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	marker := slog.New(slog.DiscardHandler)
	slog.SetDefault(marker)

	return marker
}

func jsonInstance(options ...Option) *Module {
	return NewModule(append([]Option{func(c *Config) { c.Format = FormatJSON }, WithWriter(io.Discard)}, options...)...)
}

// runInstances runs modules in one runtime until every logger is provided.
func runInstances(t *testing.T, modules ...lakta.Module) (lakta.Instances[*slog.Logger], error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var loggers lakta.Instances[*slog.Logger]

	probe := lakta.Provide(func(instances lakta.Instances[*slog.Logger]) *struct{} {
		loggers = instances
		cancel()
		return &struct{}{}
	})

	rt := lakta.NewRuntime(append(modules, probe)...)
	testza.AssertNil(t, rt.Validate())

	return loggers, rt.RunContext(ctx) //nolint:wrapcheck // tests assert on the runtime's own error
}

//nolint:paralleltest // asserts on the global slog default; serial by design
func TestGlobal_SingleInstanceSetsDefault(t *testing.T) {
	markDefault(t)

	loggers, err := runInstances(t, jsonInstance())
	testza.AssertNil(t, err)

	logger, err := loggers.Get(lakta.DefaultInstance)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, slog.Default() == logger)
}

//nolint:paralleltest // asserts on the global slog default; serial by design
func TestGlobal_DefaultBelongsToTheGlobalInstance(t *testing.T) {
	markDefault(t)

	// The non-global instance inits last: it would win the default if it set it.
	loggers, err := runInstances(
		t,
		jsonInstance(WithName(instanceApp)),
		jsonInstance(WithName(instanceAudit), func(c *Config) { c.Global = false }),
	)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{instanceApp, instanceAudit}, loggers.Names())

	app, err := loggers.Get(instanceApp)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, slog.Default() == app)
}

//nolint:paralleltest // asserts on the global slog default; serial by design
func TestGlobal_TwoGlobalInstancesFailStartup(t *testing.T) {
	markDefault(t)

	_, err := runInstances(t, jsonInstance(WithName(instanceApp)), jsonInstance(WithName(instanceAudit)))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `"app" and "audit"`)
	testza.AssertContains(t, err.Error(), "global: false")
}

//nolint:paralleltest // asserts on the global slog default; serial by design
func TestGlobal_ConfigKeyDisablesDefault(t *testing.T) {
	marker := markDefault(t)

	h := testkit.NewHarness(t).WithData(map[string]any{
		keyModules: map[string]any{
			keyLogging: map[string]any{
				keySlog: map[string]any{
					keyDefault: map[string]any{"global": false},
				},
			},
		},
	})

	m := jsonInstance()
	testza.AssertNil(t, m.LoadConfig(lakta.MustInvoke[*koanf.Koanf](h.Ctx())))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	testza.AssertFalse(t, m.config.Global)
	testza.AssertTrue(t, slog.Default() == marker)

	_, err := lakta.Invoke[*slog.Logger](h.Ctx())
	testza.AssertNil(t, err)
}
