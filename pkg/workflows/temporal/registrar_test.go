package temporal_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	pkgtemporal "github.com/Vilsol/lakta/pkg/workflows/temporal"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

// activities stands in for an app's activity struct and records the workers it
// was registered on.
type activities struct {
	workers []worker.Worker
}

func newActivities() *activities { return &activities{} }

func (a *activities) register(w worker.Worker) { a.workers = append(a.workers, w) }

func newRegistrarModule(options ...pkgtemporal.Option) *pkgtemporal.Module {
	return pkgtemporal.NewModule(append([]pkgtemporal.Option{
		func(c *pkgtemporal.Config) {
			c.Target = "127.0.0.1:1"
			c.TaskQueue = "q"
		},
	}, options...)...)
}

func initModule(t *testing.T, h *testkit.Harness, m *pkgtemporal.Module) error {
	t.Helper()
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	return lakta.InitModule(h.Ctx(), m) //nolint:wrapcheck // the tests assert on the module's own error
}

func TestWithRegistrar_ReceivesDependencies(t *testing.T) {
	t.Parallel()

	acts := newActivities()
	h := testkit.WithValue(testkit.NewHarness(t), acts)

	var sawCtx bool
	m := newRegistrarModule(
		pkgtemporal.WithRegistrar(func(w worker.Worker, a *activities) { a.register(w) }),
		pkgtemporal.WithRegistrar(func(ctx context.Context, w worker.Worker, a *activities) error {
			sawCtx = ctx != nil
			a.register(w)
			return nil
		}),
	)

	testza.AssertNil(t, lakta.NewRuntime(m, lakta.Provide(newActivities)).Validate())
	testza.AssertNil(t, initModule(t, h, m))
	testza.AssertTrue(t, sawCtx)
	testza.AssertEqual(t, 2, len(acts.workers))
	testza.AssertNotNil(t, acts.workers[0])
}

func TestWithRegistrar_ErrorFailsInit(t *testing.T) {
	t.Parallel()

	h := testkit.WithValue(testkit.NewHarness(t), newActivities())
	m := newRegistrarModule(pkgtemporal.WithRegistrar(func(worker.Worker, *activities) error {
		return errors.New("bad registration")
	}))

	err := initModule(t, h, m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "bad registration")
}

func TestWithRegistrar_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := newRegistrarModule(pkgtemporal.WithRegistrar(func(worker.Worker, *activities) {}))

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "activities")
}

func TestWithRegistrar_LegacySignatures(t *testing.T) {
	t.Parallel()

	var calls int
	legacy := func(_ context.Context, w worker.Worker) error {
		if w != nil {
			calls++
		}
		return nil
	}

	m := newRegistrarModule(
		pkgtemporal.WithRegistrar(legacy),
		pkgtemporal.WithRegistrar(pkgtemporal.Registrar(legacy)),
	)

	for _, c := range m.Constructors() {
		testza.AssertEqual(t, 0, len(c.Dependencies()))
	}
	testza.AssertNil(t, lakta.NewRuntime(m).Validate())
	testza.AssertNil(t, initModule(t, testkit.NewHarness(t), m))
	testza.AssertEqual(t, 2, calls)
}

func TestWithRegistrar_MayTakeTheModulesOwnClient(t *testing.T) {
	t.Parallel()

	var got client.Client
	m := newRegistrarModule(pkgtemporal.WithRegistrar(func(_ worker.Worker, c client.Client) { got = c }))

	testza.AssertNil(t, lakta.NewRuntime(m).Validate())
	testza.AssertNil(t, initModule(t, testkit.NewHarness(t), m))
	testza.AssertNotNil(t, got)
}

func TestWithRegistrar_RejectsNonRegistrars(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { pkgtemporal.WithRegistrar("not a function") })
	testza.AssertPanics(t, func() { pkgtemporal.WithRegistrar(func(worker.Worker) int { return 0 }) })
}
