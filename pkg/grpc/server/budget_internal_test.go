package grpcserver

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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

// The numbers are today's count plus a little slack where slog, grpc-go or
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
		// lakta.JoinContext: a cancel context, its AfterFunc registration and the release closure.
		callContextJoin: 7,
		// On the no-op providers of a service without the otel module: the span
		// and the context carrying it, the outcome the boundary reports to, the
		// call, the carrier the trace context is read through, and the option
		// lists of the three measurements.
		SlotTelemetry.String(): 11,
		// On the SDK, for a call that is sampled out: the metrics are recorded.
		callTelemetrySDK: 10,
		// The same continuing the caller's trace, read from the metadata.
		callTelemetryTraced: 13,
		// A generated ULID, the response header metadata, and lakta.WithRequestID
		// deriving the request's logger (most of it).
		SlotRequestID.String(): 17,
		// The same without generating the ID.
		callRequestIDInbound: 16,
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

// A failed call builds a status with an ErrorInfo detail and logs the cause.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_FailedCall(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	assertAllocBudget(t, slotCalls(t, formattingLogger(), apperrors.NotFound("no such thing")), map[string]float64{
		// status.New, the ErrorInfo and its Any, and the wire copy of the AppError.
		// Field violations and metadata add to it.
		SlotErrorBoundary.String(): 13,
	})

	// The access log sits outside the boundary and sees the rendered status.
	assertAllocBudget(t, slotCalls(t, formattingLogger(), status.Error(codes.NotFound, "no such thing")), map[string]float64{
		SlotAccessLog.String(): 1,
	})
}
