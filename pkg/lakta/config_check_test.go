package lakta_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const cfgPath = "modules.a.x.default"

var errCfgInvalid = errors.New("bad value")

// cfgModule is a Configurable, validating module that records whether Init ran.
type cfgModule struct {
	path    string
	invalid bool
	inited  bool
}

func (m *cfgModule) ConfigPath() string             { return m.path }
func (m *cfgModule) LoadConfig(*koanf.Koanf) error  { return nil }
func (m *cfgModule) Init() error                    { m.inited = true; return nil }
func (m *cfgModule) Shutdown(context.Context) error { return nil }

func (m *cfgModule) ValidateConfig() error {
	if m.invalid {
		return errCfgInvalid
	}
	return nil
}

func cfgCtx(t *testing.T, data map[string]any) context.Context {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(data), nil))

	ctx := lakta.NewContext(t.Context())
	lakta.ProvideValue(ctx, k)

	return ctx
}

func TestRuntime_ReportsEveryInvalidConfigAndInitsNothingAfter(t *testing.T) {
	t.Parallel()

	first := &cfgModule{path: cfgPath}
	second := &cfgModule{path: "modules.a.y.default", invalid: true}
	third := &cfgModule{path: "modules.a.z.default", invalid: true}
	fourth := &cfgModule{path: "modules.a.w.default"}

	err := lakta.NewRuntime(first, second, third, fourth).RunContext(cfgCtx(t, nil))
	testza.AssertTrue(t, errors.Is(err, errCfgInvalid))
	testza.AssertContains(t, err.Error(), "invalid configuration")
	testza.AssertEqual(t, 2, strings.Count(err.Error(), "bad value"))
	testza.AssertTrue(t, first.inited)
	testza.AssertFalse(t, fourth.inited)
}

func TestRuntime_UnclaimedConfigSectionWarnsOrFailsUnderStrict(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"a": map[string]any{"x": map[string]any{
		"default": map[string]any{"k": 1},
		"defolt":  map[string]any{"k": 2},
	}}}}

	// Default: a warning only, the runtime starts.
	ctx, cancel := context.WithCancel(cfgCtx(t, data))
	stop := testkit.NewMockModule()
	stop.OnInit = func(context.Context) error { cancel(); return nil }
	testza.AssertNil(t, lakta.NewRuntime(&cfgModule{path: cfgPath}, stop).RunContext(ctx))

	// Strict: the mistyped instance name fails startup and names what exists.
	strict := cfgCtx(t, data)
	lakta.ProvideValue(strict, lakta.StrictConfig(true))

	err := lakta.NewRuntime(&cfgModule{path: cfgPath}).RunContext(strict)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.a.x.defolt (this service reads: default)")
}
