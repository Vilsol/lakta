package connectclient

import (
	"testing"

	"github.com/MarvinJWendt/testza"
)

const budgetRuns = 200

// assertAllocBudget fails when a direct slot call allocates more than its
// budget. A piece missing from budget is not checked.
func assertAllocBudget(t *testing.T, calls []slotCall, budget map[string]float64) {
	t.Helper()

	checked := 0
	for _, call := range calls {
		limit, ok := budget[call.name]
		if !ok {
			continue
		}
		checked++

		allocs := testing.AllocsPerRun(budgetRuns, func() { _ = call.run() })
		testza.AssertTrue(t, allocs <= limit, "%s allocates %v times per call, budget %v", call.name, allocs, limit)
	}
	testza.AssertEqual(t, len(budget), checked)
}

// The numbers are today's count plus one. Raise one only for a change that
// buys something per call, such as a second forwarded header.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_SuccessfulCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, nil), map[string]float64{
		// With no otel module, so nothing is recorded: the span and the outcome
		// in the context, and the measurement. All of it is pkg/telemetry's;
		// the procedure's span name and attributes are built once.
		callTelemetry: 7,
		// No verified client IP in the context: nothing to forward.
		callClientIP: 0,
		// The header value.
		callRequestID: 2,
		// Nothing to forward outside a request.
		callRequestIDAbsent: 0,
		// A call that succeeds is not looked at.
		callErrorMapping: 0,
		// context.WithTimeout for max_deadline.
		callDeadline: 5,
		// The caller's own deadline is the shorter one: nothing to add.
		callDeadlineOwn: 0,
		// "Bearer " + token and the header value, for WithToken; AsService
		// also asks the token source.
		callCredentials: 3,
	})
}

// A failed call becomes a DownstreamError built from the Connect error and
// its ErrorInfo detail; field violations and metadata add to it.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_FailedCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, notFound(t)), map[string]float64{callErrorMapping: 5})
}
