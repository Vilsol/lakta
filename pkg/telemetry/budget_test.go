package telemetry_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"go.opentelemetry.io/otel/propagation"
)

// Telemetry runs on every request, call and task. What it allocates with
// telemetry switched off is the span, the call, the outcome and the contexts
// that carry them; a label or an option built per request would show up here.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget(t *testing.T) {
	if raceEnabled || testing.CoverMode() != "" {
		t.Skip("allocation counts differ under the race detector and coverage")
	}

	const (
		serverBudget = 4
		taskBudget   = 2
	)

	providers := benchProviders()["noop"]

	server, err := telemetry.NewServer(providers, transportFb, instance)
	testza.AssertNil(t, err)

	headers := propagation.MapCarrier{}
	allocs := testing.AllocsPerRun(200, func() {
		_, call := server.Start(context.Background(), getOrder, getOrder, headers)
		call.End("", nil)
	})
	testza.AssertTrue(t, allocs <= serverBudget, "a served request allocates %v, budget %d", allocs, serverBudget)

	mw, err := telemetry.Task(providers)
	testza.AssertNil(t, err)

	task := lakta.Task{Kind: lakta.TaskJob, Name: cleanupJob, Instance: instance}
	run := func(context.Context) error { return nil }
	allocs = testing.AllocsPerRun(200, func() { _ = mw(context.Background(), task, run) })
	testza.AssertTrue(t, allocs <= taskBudget, "a task run allocates %v, budget %d", allocs, taskBudget)
}
