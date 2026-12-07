package httpclient

import (
	"testing"

	"github.com/MarvinJWendt/testza"
)

const budgetRuns = 200

// assertAllocBudget fails when a direct middleware call allocates more than
// its budget. A piece missing from budget is not checked.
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
		testza.AssertTrue(t, allocs <= limit, "%s allocates %v times per round trip, budget %v", call.name, allocs, limit)
	}
	testza.AssertEqual(t, len(budget), checked)
}

// Every number includes the one allocation of the stub's response. Beyond
// that they are today's count plus one where the middleware copies the
// request, and exact where it has nothing to do. Raise one only for a change
// that buys something per round trip, such as a second forwarded header.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_RoundTrip(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, nil), map[string]float64{
		// With no otel module, so nothing is recorded: the span and the
		// outcome in the context (most of it), a copy of the headers for the
		// trace context, the request under the span's context and the status
		// attribute. A response with a body adds the wrapper that ends the call.
		callTelemetry: 11,
		// A name from WithProcedure is read from the context, not built.
		callTelemetryNamed: 11,
		// A clone of the request to set the header on.
		callRequestID: 7,
		// Nothing to forward outside a request.
		callRequestIDAbsent: 1,
		// A round trip that got a response is not looked at.
		callErrorMapping: 1,
		// context.WithTimeout for max_deadline, the request under it, and the
		// body wrapper that releases it.
		callDeadline: 8,
		// The caller's own deadline is the shorter one: nothing to add.
		callDeadlineOwn: 1,
		// The resolved URL and a clone of the request to carry it.
		callBaseURL: 10,
	})
}

// A round trip without a response becomes a DownstreamError.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_FailedRoundTrip(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, errRefused), map[string]float64{callErrorMapping: 2})
}
