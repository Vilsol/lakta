package lakta_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
)

const budgetRuns = 200

// The numbers are today's count, with a little slack where log/slog does the
// allocating. Raise one only for a change that buys something on every
// request or task; the lookups stay at zero whatever happens.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	runtime := runtimeContext(t)
	request := requestContext(t, runtime)
	logged := slox.Into(context.Background(), formattingLogger())
	inRequest := lakta.WithRequestID(logged, benchKnownID)
	runner, task := lakta.DefaultTaskRunner(), benchTask()

	base, cancel := context.WithCancel(lakta.NewContext(context.Background()))
	defer cancel()

	for _, piece := range []struct {
		name   string
		budget float64
		run    func()
	}{
		// Handlers call these per request: the documentation promises they do not allocate.
		{"InvokeNamed", 0, func() { _, _, _ = lakta.InvokeNamed[*pool](request, benchReplica) }},
		{"InvokeNamed without a name", 0, func() { _, _, _ = lakta.InvokeNamed[*pool](request, "") }},
		{"Invoke", 0, func() { _, _ = lakta.Invoke[*registry](request) }},
		{"Invoke on the runtime context", 0, func() { _, _ = lakta.Invoke[*pool](runtime) }},
		// The ID's text.
		{"NewRequestID", 1, func() { _ = lakta.NewRequestID() }},
		// Two context values, the boxed ID, the attribute slice and the logger;
		// the other five are the JSON handler cloning itself with the attribute.
		{"WithRequestID", 12, func() { _ = lakta.WithRequestID(logged, benchKnownID) }},
		// A cancel context, its registration with the runtime context and the release closure.
		{"JoinContext", 7, func() {
			_, release := lakta.JoinContext(base, context.Background())
			release()
		}},
		// One closure per middleware of the default pipeline; a fourth default slot adds one.
		{"TaskRunner.RunGuarded for a task a request started", 4, func() { _ = runner.RunGuarded(inRequest, task, succeedTask) }},
		// The same plus a new ID and WithRequestID.
		{"TaskRunner.RunGuarded for a task nothing started", 16, func() { _ = runner.RunGuarded(logged, task, succeedTask) }},
	} {
		allocs := testing.AllocsPerRun(budgetRuns, piece.run)
		testza.AssertTrue(t, allocs <= piece.budget, "%s allocates %v times per call, budget %v", piece.name, allocs, piece.budget)
	}
}
