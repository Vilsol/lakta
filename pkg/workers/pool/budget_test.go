package pool_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/workers/pool"
)

const budgetRuns = 200

// A Submit round trip through the default pipeline. Today a task a request
// started costs 5 on a pool built with New: the detached context, one closure
// per default middleware (3) and the request ID read through that context. A
// task nothing started costs 16: a new ID and the logger that carries it, most
// of it log/slog cloning the handler. A module's pool adds telemetry, 5 more
// when no SDK is installed: its closure, the span's name and the placeholder
// span of the process-wide tracer (3). Raise one only for a change every task
// benefits from.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Submit(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	bare := pool.New(pool.PoolConfig{Workers: 1})
	defer func() { _ = bare.Close(context.Background()) }()

	done := make(chan struct{}, 1)
	fn := func(context.Context) error { //nolint:unparam // the signature Submit takes
		done <- struct{}{}
		return nil
	}

	cases := []struct {
		name    string
		pool    *pool.Pool
		budgets map[string]float64
	}{
		{"New", bare, map[string]float64{benchInRequest: 6, benchNoRequest: 18}},
		{"module", modulePool(t, nil), map[string]float64{benchInRequest: 11, benchNoRequest: 23}},
	}
	for _, tc := range cases {
		for _, c := range benchContexts() {
			allocs := testing.AllocsPerRun(budgetRuns, func() {
				_ = tc.pool.Submit(c.ctx, fn)
				<-done
			})
			testza.AssertTrue(t, allocs <= tc.budgets[c.name],
				"%s/%s: a submitted task allocates %v times, budget %v", tc.name, c.name, allocs, tc.budgets[c.name])
		}
	}
}
