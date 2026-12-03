package pool_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/workers/pool"
)

const budgetRuns = 200

// A Submit round trip through the default pipeline. Today a task a request
// started costs 5: the detached context, one closure per default middleware
// (3) and the request ID read through that context. A task nothing started
// costs 16: a new ID and the logger that carries it, most of it log/slog
// cloning the handler. Raise one only for a change every task benefits from.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Submit(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	p := pool.New(pool.PoolConfig{Workers: 1})
	defer func() { _ = p.Close(context.Background()) }()

	done := make(chan struct{}, 1)
	fn := func(context.Context) error { //nolint:unparam // the signature Submit takes
		done <- struct{}{}
		return nil
	}

	budgets := map[string]float64{"in-request": 6, "no-request": 18}
	for _, c := range benchContexts() {
		allocs := testing.AllocsPerRun(budgetRuns, func() {
			_ = p.Submit(c.ctx, fn)
			<-done
		})
		testza.AssertTrue(t, allocs <= budgets[c.name], "%s: a submitted task allocates %v times, budget %v", c.name, allocs, budgets[c.name])
	}
}
