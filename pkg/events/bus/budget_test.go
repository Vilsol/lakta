package bus_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/events/bus"
)

const budgetRuns = 200

// Publishing to a sync subscriber allocates nothing. An async delivery through
// the default pipeline costs 6 today for an event a request published: the
// detached context, the boxed event, one closure per default middleware (3)
// and the request ID read through that context. An event nothing started
// costs 17: a new ID and the logger that carries it, most of it log/slog
// cloning the handler. Raise one only for a change every delivery benefits from.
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

	queued := bus.NewBus(0)
	defer func() { _ = queued.Close(context.Background()) }()

	done := make(chan struct{}, 1)
	bus.SubscribeAsync(queued, func(context.Context, userCreated) error {
		done <- struct{}{}
		return nil
	})

	budgets := map[string]float64{"in-request": 7, "no-request": 19}
	for _, c := range benchContexts() {
		allocs = testing.AllocsPerRun(budgetRuns, func() {
			_ = bus.Publish(c.ctx, queued, userCreated{ID: 1})
			<-done
		})
		testza.AssertTrue(t, allocs <= budgets[c.name], "%s: an async delivery allocates %v times, budget %v", c.name, allocs, budgets[c.name])
	}
}
