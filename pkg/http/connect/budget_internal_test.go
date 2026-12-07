package connect

import (
	stderrors "errors"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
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

// The numbers are today's count plus a little slack where slog, connect or
// protovalidate do the allocating. Raise one only for a change that buys
// something per call: a new field on the access log line, a second response
// header, a deadline configured by default.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_SuccessfulCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, formattingLogger(), nil), map[string]float64{
		// With no otel module, so nothing is recorded: the span and the outcome
		// in the context, and the measurement. All of it is pkg/telemetry's;
		// the procedure's span name and attributes are built once.
		SlotTelemetry.String(): 7,
		// A plaintext request is passed on as it came; a client certificate or
		// a trusted X-Client-IP derives a context and copies the request.
		callHTTPMiddlewares: 0,
		// A generated ULID, the response header, and lakta.WithRequestID
		// deriving the request's logger (most of it).
		SlotRequestID.String(): 15,
		// The same without generating the ID.
		callRequestIDInbound: 13,
		// One formatted line, no boxed attributes.
		SlotAccessLog.String(): 1,
		// Nothing to do for a call that succeeds.
		SlotErrorBoundary.String(): 0,
		SlotRecovery.String():      0,
		// No deadline is configured by default; one costs a context.WithTimeout.
		SlotDeadline.String(): 0,
		// A message without rules; a message with rules pays for evaluating them.
		SlotValidate.String(): 1,
	})
}

// A failed call builds a connect.Error with an ErrorInfo detail and logs the cause.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_FailedCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, formattingLogger(), apperrors.NotFound(noSuchThing)), map[string]float64{
		// The connect.Error, the ErrorInfo and its Any, and the wire copy of the
		// AppError. Field violations and metadata add to it.
		SlotErrorBoundary.String(): 11,
	})

	// The access log sits outside the boundary and sees the rendered error.
	rendered := connect.NewError(connect.CodeNotFound, stderrors.New(noSuchThing))
	assertAllocBudget(t, slotCalls(t, formattingLogger(), rendered), map[string]float64{
		// connect.CodeOf looks for the *connect.Error.
		SlotAccessLog.String(): 2,
	})
}
