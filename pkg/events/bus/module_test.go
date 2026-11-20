package bus_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/events/bus"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestModule_ProvidesBusInDI(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := bus.NewModule()

	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

	b, err := lakta.Invoke[*bus.Bus](h.Ctx())
	testza.AssertNoError(t, err)
	testza.AssertNotNil(t, b)
}

func TestModule_ConfigPath(t *testing.T) {
	t.Parallel()
	testza.AssertEqual(t, "modules.events.bus.default", bus.NewModule().ConfigPath())
	testza.AssertEqual(t, "modules.events.bus.custom", bus.NewModule(bus.WithName("custom")).ConfigPath())
}

func TestModule_ShutdownClosesBus(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	m := bus.NewModule()
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

	b, err := lakta.Invoke[*bus.Bus](h.Ctx())
	testza.AssertNoError(t, err)

	testza.AssertNoError(t, m.Shutdown(h.Ctx()))

	testza.AssertErrorIs(t, bus.Publish(h.Ctx(), b, userCreated{ID: 1}), bus.ErrBusClosed)
}

func TestModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var names []string

	err := lakta.NewRuntime(
		bus.NewModule(bus.WithName("orders")),
		bus.NewModule(bus.WithName("audit")),
		lakta.Provide(func(instances lakta.Instances[*bus.Bus]) {
			names = instances.Names()
			cancel()
		}),
	).RunContext(ctx)

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, []string{"audit", "orders"}, names)
}
