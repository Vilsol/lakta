package lakta_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
)

type pool struct{ dsn string }

type registry struct{ checks []string }

// poolModule provides a *pool under its own instance name and optionally
// registers itself with a registry, all declared by its Init signature.
type poolModule struct {
	lakta.NamedBase

	enabled  bool
	shutdown bool
}

func newPoolModule(name string) *poolModule {
	return &poolModule{NamedBase: lakta.NewNamedBase(name), enabled: true}
}

func (m *poolModule) Init(_ context.Context, reg lakta.Optional[*registry]) (*pool, error) {
	if r, ok := reg.Get(); ok {
		r.checks = append(r.checks, m.Name())
	}
	return &pool{dsn: m.Name()}, nil
}

func (m *poolModule) Shutdown(context.Context) error {
	m.shutdown = true
	return nil
}

func (m *poolModule) Enabled() bool { return m.enabled }

type registryModule struct{}

func (registryModule) Init() *registry                { return &registry{} }
func (registryModule) Shutdown(context.Context) error { return nil }

type repo struct{ primary, replica *pool }

func newRepo(pools lakta.Instances[*pool]) (*repo, error) {
	primary, err := pools.Get("primary")
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	replica, err := pools.Get("replica")
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	return &repo{primary: primary, replica: replica}, nil
}

// runUntilInit runs the modules plus a probe that captures a value and stops the runtime.
func runUntilInit[T any](t *testing.T, modules ...lakta.Module) (T, error) { //nolint:ireturn
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var got T

	probe := lakta.Provide(func(v T) *struct{} {
		got = v
		cancel()
		return &struct{}{}
	})

	return got, lakta.NewRuntime(append(modules, probe)...).RunContext(ctx) //nolint:wrapcheck // tests assert on the runtime's own error
}

func TestModule_InitSignatureDeclaresDependenciesAndProvides(t *testing.T) {
	t.Parallel()

	// Listed consumer-first: order comes from the signatures.
	reg, err := runUntilInit[*registry](t, newPoolModule("main"), registryModule{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"main"}, reg.checks)
}

func TestInstances_TwoInstancesOfOneModule(t *testing.T) {
	t.Parallel()

	r, err := runUntilInit[*repo](t, lakta.Provide(newRepo), newPoolModule("primary"), newPoolModule("replica"))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "primary", r.primary.dsn)
	testza.AssertEqual(t, "replica", r.replica.dsn)
}

func TestInstances_UnknownNameListsWhatExists(t *testing.T) {
	t.Parallel()

	_, err := runUntilInit[*repo](t, lakta.Provide(newRepo), newPoolModule("primary"), newPoolModule("other"))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `no instance "replica"`)
	testza.AssertContains(t, err.Error(), "other, primary")
}

func TestPlainParameter_ResolvesSingleOrDefaultInstance(t *testing.T) {
	t.Parallel()

	single, err := runUntilInit[*pool](t, newPoolModule("main"))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "main", single.dsn)

	def, err := runUntilInit[*pool](t, newPoolModule("replica"), newPoolModule(lakta.DefaultInstance))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, lakta.DefaultInstance, def.dsn)
}

func TestPlainParameter_AmbiguousInstancesFail(t *testing.T) {
	t.Parallel()

	_, err := runUntilInit[*pool](t, newPoolModule("primary"), newPoolModule("replica"))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "several instances (primary, replica)")
}

func TestValidate_SameTypeSameInstanceNamesBothModules(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(newPoolModule("main"), newPoolModule("main")).Validate()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `both provide *lakta_test.pool for instance "main"`)
}

func TestDisableable_SkippedAndReportedToDependents(t *testing.T) {
	t.Parallel()

	disabled := newPoolModule("main")
	disabled.enabled = false

	_, err := runUntilInit[*pool](t, disabled)
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "*lakta_test.poolModule would provide it but is disabled")
	testza.AssertFalse(t, disabled.shutdown)

	// Nothing depends on it: the runtime starts and never touches the module.
	_, err = runUntilInit[*registry](t, disabled, registryModule{})
	testza.AssertNil(t, err)
	testza.AssertFalse(t, disabled.shutdown)
}

type decliningModule struct{}

func (decliningModule) Init() (*pool, error)           { return nil, nil } //nolint:nilnil // declining to provide is the case under test
func (decliningModule) Shutdown(context.Context) error { return nil }

func TestModule_NilResultIsNotRegistered(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(t.Context())
	testza.AssertNil(t, lakta.InitModule(ctx, decliningModule{}))

	_, err := lakta.Invoke[*pool](ctx)
	testza.AssertNotNil(t, err)
}

type noInitModule struct{}

func (noInitModule) Shutdown(context.Context) error { return nil }

func TestValidate_ModuleWithoutInit(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(noInitModule{}).Validate()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "has no Init method")
}

func TestOptional_AbsentAndPresent(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(t.Context())

	absent, err := lakta.Invoke[lakta.Optional[*pool]](ctx)
	testza.AssertNil(t, err)
	_, ok := absent.Get()
	testza.AssertFalse(t, ok)

	lakta.ProvideValue(ctx, &pool{dsn: "x"})

	present, err := lakta.Invoke[lakta.Optional[*pool]](ctx)
	testza.AssertNil(t, err)
	p, ok := present.Get()
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, "x", p.dsn)
}

func TestInvokeNamed_ReportsResolvedInstance(t *testing.T) {
	t.Parallel()

	ctx := lakta.NewContext(t.Context())
	testza.AssertNil(t, lakta.InitModule(ctx, newPoolModule("main")))

	// An empty name resolves like a plain dependency and says which instance that was.
	p, instance, err := lakta.InvokeNamed[*pool](ctx, "")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "main", instance)
	testza.AssertEqual(t, "main", p.dsn)

	_, _, err = lakta.InvokeNamed[*pool](ctx, "replica")
	testza.AssertNotNil(t, err)
}

func TestWiringOf_DerivedFromInitSignature(t *testing.T) {
	t.Parallel()

	w, err := lakta.WiringOf(newPoolModule("main"))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*pool]()}, w.Provides)
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*registry]()}, w.Optional)
	testza.AssertEqual(t, 0, len(w.Required))
}

func TestRuntime_ReadyClosesAfterInit(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	rt := lakta.NewRuntime(newPoolModule("main"))

	select {
	case <-rt.Ready():
		t.Fatal("ready before the runtime ran")
	default:
	}

	done := make(chan error, 1)
	go func() { done <- rt.RunContext(ctx) }()

	<-rt.Ready()
	cancel()
	testza.AssertNil(t, <-done)
}

func TestRuntime_ReadyStaysOpenWhenBootFails(t *testing.T) {
	t.Parallel()

	rt := lakta.NewRuntime(noInitModule{})
	testza.AssertNotNil(t, rt.RunContext(t.Context()))

	select {
	case <-rt.Ready():
		t.Fatal("ready after a failed boot")
	default:
	}
}
