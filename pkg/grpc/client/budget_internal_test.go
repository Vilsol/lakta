package grpcclient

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

		allocs := testing.AllocsPerRun(budgetRuns, func() { _ = call.run(call.ctx) })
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
		// On the no-op providers of a service without the otel module: the span
		// and the context carrying it, the call and its outcome, the carrier the
		// trace context would be written through, and the option list of the
		// measurement.
		callTelemetry: 9,
		// On the SDK, for a call that is sampled out: the trace context is still
		// sent, in a copy of the outgoing metadata.
		callTelemetrySDK: 14,
		// The outgoing metadata with the ID in it, and the context that carries it.
		callRequestID: 6,
		// Nothing to forward outside a request.
		callRequestIDAbsent: 0,
		// A call that succeeds is not looked at.
		callErrorMapping: 0,
		// context.WithTimeout for max_deadline.
		callDeadline: 5,
		// The caller's own deadline is the shorter one: nothing to add.
		callDeadlineOwn: 0,
	})
}

// A failed call becomes a DownstreamError built from the status and its
// ErrorInfo detail; field violations and metadata add to it.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_FailedCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, notFoundStatus(t)), map[string]float64{callErrorMapping: 6})
}
