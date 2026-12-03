package lakta_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

type ctorRepo struct{ dsn string }

type ctorService struct{ repo *ctorRepo }

type ctorHandlers struct{ svc *ctorService }

func newCtorRepo(dsn string) *ctorRepo { return &ctorRepo{dsn: dsn} }

func newCtorService(repo *ctorRepo) (*ctorService, error) { return &ctorService{repo: repo}, nil }

func newCtorHandlers(svc *ctorService) *ctorHandlers { return &ctorHandlers{svc: svc} }

var errCtorBoom = errors.New("boom")

func newCtorFailing(_ string) (*ctorRepo, error) { return nil, errCtorBoom }

func ctorCtx(t *testing.T) context.Context {
	t.Helper()
	return lakta.NewContext(t.Context())
}

func TestConstructor_DerivesDependenciesAndProvides(t *testing.T) {
	t.Parallel()

	c := lakta.NewConstructor(newCtorService)

	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*ctorRepo]()}, c.Dependencies())
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*ctorService]()}, c.Provides())
	testza.AssertContains(t, c.Name(), "newCtorService")
}

func TestConstructor_CallResolvesParameters(t *testing.T) {
	t.Parallel()

	ctx := ctorCtx(t)
	lakta.ProvideValue(ctx, "postgres://x")

	out, err := lakta.NewConstructor(newCtorRepo).Call(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "postgres://x", out[0].(*ctorRepo).dsn) //nolint:forcetypeassert
}

func TestConstructor_CallReportsMissingDependency(t *testing.T) {
	t.Parallel()

	_, err := lakta.NewConstructor(newCtorService).Call(ctorCtx(t))
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "newCtorService")
	testza.AssertContains(t, err.Error(), "*lakta_test.ctorRepo")
}

func TestConstructor_CallPropagatesError(t *testing.T) {
	t.Parallel()

	ctx := ctorCtx(t)
	lakta.ProvideValue(ctx, "dsn")

	_, err := lakta.NewConstructor(newCtorFailing).Call(ctx)
	testza.AssertTrue(t, errors.Is(err, errCtorBoom))
}

func TestNewConstructor_PanicsOnNonFunction(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { lakta.NewConstructor(42) })
	testza.AssertPanics(t, func() { lakta.NewConstructor(func(_ ...string) {}) })
}

func TestProvide_BuildsConstructorsInAnyOrder(t *testing.T) {
	t.Parallel()

	ctx := ctorCtx(t)
	lakta.ProvideValue(ctx, "dsn")

	m := lakta.Provide(newCtorHandlers, newCtorService, newCtorRepo)
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	h, err := lakta.Invoke[*ctorHandlers](ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "dsn", h.svc.repo.dsn)
}

func TestProvide_DeclaresOnlyExternalDependencies(t *testing.T) {
	t.Parallel()

	m := lakta.Provide(newCtorHandlers, newCtorService, newCtorRepo)

	p, ok := m.(lakta.Provider)
	testza.AssertTrue(t, ok)
	testza.AssertLen(t, p.Provides(), 3)

	d, ok := m.(lakta.Dependent)
	testza.AssertTrue(t, ok)
	required, optional := d.Dependencies()
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[string]()}, required)
	testza.AssertNil(t, optional)
}

func TestProvide_UnmetDependencyFailsValidateBeforeInit(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(lakta.Provide(newCtorService)).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "constructor ")
	testza.AssertContains(t, err.Error(), "newCtorService requires type *lakta_test.ctorRepo")
}

func TestProvide_DuplicateTypeFailsInit(t *testing.T) {
	t.Parallel()

	ctx := ctorCtx(t)
	lakta.ProvideValue(ctx, "dsn")

	err := lakta.InitModule(ctx, lakta.Provide(newCtorRepo, newCtorRepo))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "already provided")
}

func TestConstructor_SuppliedAndContextParameters(t *testing.T) {
	t.Parallel()

	type app struct{ routes []string }

	ctx := context.WithValue(ctorCtx(t), ctxKey{}, "call-ctx")
	lakta.ProvideValue(ctx, newCtorRepo("dsn"))

	var gotCtxValue any

	c := lakta.NewConstructor(func(ctx context.Context, a *app, repo *ctorRepo) {
		gotCtxValue = ctx.Value(ctxKey{})
		a.routes = append(a.routes, repo.dsn)
	}, reflect.TypeFor[*app]())

	// Neither the context nor the supplied type counts as a DI dependency.
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[*ctorRepo]()}, c.Dependencies())

	a := &app{}
	_, err := c.Call(ctx, a)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"dsn"}, a.routes)
	testza.AssertEqual(t, "call-ctx", gotCtxValue)

	_, err = c.Call(ctx)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "was not supplied")
}

type ctxKey struct{}

type requestKey struct{}

func TestJoinContext(t *testing.T) {
	t.Parallel()

	base, cancelBase := context.WithCancel(context.WithValue(t.Context(), ctxKey{}, "base"))
	request, cancelRequest := context.WithCancel(context.WithValue(t.Context(), requestKey{}, 1))
	defer cancelRequest()

	joined, release := lakta.JoinContext(base, request)
	defer release()

	testza.AssertEqual(t, "base", joined.Value(ctxKey{}))
	testza.AssertEqual(t, 1, joined.Value(requestKey{}))
	testza.AssertNil(t, joined.Err())

	cancelBase()
	<-joined.Done()
	testza.AssertNotNil(t, joined.Err())

	// Request values win over base, and request cancellation propagates.
	override := context.WithValue(request, ctxKey{}, "request")
	joined2, release2 := lakta.JoinContext(context.WithValue(t.Context(), ctxKey{}, "base"), override)
	defer release2()
	testza.AssertEqual(t, "request", joined2.Value(ctxKey{}))
	cancelRequest()
	<-joined2.Done()
}

type lateProvider struct{}

func (lateProvider) Init(context.Context) error     { return nil }
func (lateProvider) Shutdown(context.Context) error { return nil }
func (lateProvider) Provides() []reflect.Type {
	return []reflect.Type{reflect.TypeFor[*ctorRepo]()}
}

func TestRuntime_RequiredDependencyDeclaredButNotProvided(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(lateProvider{}, lakta.Provide(newCtorService)).RunContext(t.Context())
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "lateProvider declares it but did not provide it during Init")
}

func TestRuntime_SeededValueSatisfiesRequiredDependency(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(ctorCtx(t))
	lakta.ProvideValue(ctx, newCtorRepo("seeded"))

	var got *ctorService

	probe := testkit.NewMockModule()
	probe.OnInit = func(ctx context.Context) error {
		got = lakta.MustInvoke[*ctorService](ctx)
		cancel()
		return nil
	}

	// No module provides *ctorRepo; the value seeded on the context does.
	err := lakta.NewRuntime(lakta.Provide(newCtorService), probe).RunContext(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "seeded", got.repo.dsn)
}

func TestConstructor_BindResolvesOnce(t *testing.T) {
	t.Parallel()

	ctx := ctorCtx(t)

	_, err := lakta.NewConstructor(func(_ context.Context, _ *ctorRepo) error { return nil }).Bind(ctx)
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))

	lakta.ProvideValue(ctx, newCtorRepo("dsn"))

	var seen []string

	run, err := lakta.NewConstructor(func(ctx context.Context, repo *ctorRepo) error {
		seen = append(seen, repo.dsn+":"+ctx.Value(ctxKey{}).(string)) //nolint:forcetypeassert
		return errCtorBoom
	}).Bind(ctx)
	testza.AssertNil(t, err)

	// The bound function needs no DI on the context it is later called with.
	_, err = run(context.WithValue(t.Context(), ctxKey{}, "run"))
	testza.AssertTrue(t, errors.Is(err, errCtorBoom))
	testza.AssertEqual(t, []string{"dsn:run"}, seen)
}

func TestConstructor_NoDependenciesRunsWithoutDI(t *testing.T) {
	t.Parallel()

	out, err := lakta.NewConstructor(func() string { return "ok" }).Call(t.Context())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []any{"ok"}, out)
}

func TestMapConstructor_KeepsTheDependenciesAndMapsTheResult(t *testing.T) {
	t.Parallel()

	base := lakta.NewConstructor(func(repo *ctorRepo) *ctorService { return &ctorService{repo: repo} })
	mapped := lakta.MapConstructor(base, func(svc *ctorService) (string, error) { return "service on " + svc.repo.dsn, nil })

	testza.AssertEqual(t, base.Name(), mapped.Name())
	testza.AssertEqual(t, base.Dependencies(), mapped.Dependencies())
	testza.AssertEqual(t, []reflect.Type{reflect.TypeFor[string]()}, mapped.Provides())

	h := testkit.NewHarness(t)
	testkit.WithValue(h, &ctorRepo{dsn: "pg"})

	results, err := mapped.Call(h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []any{"service on pg"}, results)

	// Mapping again composes.
	twice := lakta.MapConstructor(mapped, func(s string) (int, error) { return len(s), nil })
	results, err = twice.Call(h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []any{len("service on pg")}, results)
}

func TestMapConstructor_NilYieldsNothingAndAnErrorNamesTheConstructor(t *testing.T) {
	t.Parallel()

	called := false
	nothing := lakta.MapConstructor(
		lakta.NewConstructor(func() *ctorService { return nil }),
		func(*ctorService) (string, error) { called = true; return "x", nil },
	)

	results, err := nothing.Call(lakta.NewContext(t.Context()))
	testza.AssertNil(t, err)
	testza.AssertLen(t, results, 0)
	testza.AssertFalse(t, called)

	failing := lakta.MapConstructor(
		lakta.NewConstructor(func() *ctorService { return &ctorService{} }),
		func(*ctorService) (string, error) { return "", errors.New("no rules") },
	)

	_, err = failing.Call(lakta.NewContext(t.Context()))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), failing.Name())
	testza.AssertContains(t, err.Error(), "no rules")
}
