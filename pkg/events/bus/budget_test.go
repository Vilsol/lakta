package bus_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/events/bus"
)

const budgetRuns = 200

// Publishing to a sync subscriber allocates nothing. An async delivery through
// the default pipeline of a bus built with NewBus costs 6 today for an event a
// request published: the detached context, the boxed event, one closure per
// default middleware (3) and the request ID read through that context. An
// event nothing started costs 17: a new ID and the logger that carries it, most
// of it log/slog cloning the handler. A module's bus adds telemetry, 5 more
// when no SDK is installed: its closure, the span's name and the placeholder
// span of the process-wide tracer (3). Raise one only for a change every
// delivery benefits from.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Publish(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	inline := bus.NewBus(0)
	bus.Subscribe(inline, func(context.Context, userCreated) error { return nil })

	allocs := testing.AllocsPerRun(budgetRuns, func() { _ = bus.Publish(context.Background(), inline, userCreated{ID: 1}) })
	testza.AssertEqual(t, 0.0, allocs)

	bare := bus.NewBus(0)
	defer func() { _ = bare.Close(context.Background()) }()

	cases := []struct {
		name    string
		bus     *bus.Bus
		budgets map[string]float64
	}{
		{"NewBus", bare, map[string]float64{benchInRequest: 7, benchNoRequest: 19}},
		{"module", moduleBus(t, nil), map[string]float64{benchInRequest: 12, benchNoRequest: 24}},
	}
	for _, tc := range cases {
		done := make(chan struct{}, 1)
		bus.SubscribeAsync(tc.bus, func(context.Context, userCreated) error {
			done <- struct{}{}
			return nil
		})

		for _, c := range benchContexts() {
			allocs = testing.AllocsPerRun(budgetRuns, func() {
				_ = bus.Publish(c.ctx, tc.bus, userCreated{ID: 1})
				<-done
			})
			testza.AssertTrue(t, allocs <= tc.budgets[c.name],
				"%s/%s: an async delivery allocates %v times, budget %v", tc.name, c.name, allocs, tc.budgets[c.name])
		}
	}
}
