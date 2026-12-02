package lakta

import "fmt"

// ClientSlot names a position in the pipeline around a call a service makes.
// Every client module runs its slots outer to inner in the order declared
// here, so the order never depends on the order options were written in.
//
// The order is what makes the built-ins compose: resilience sits outside the
// deadline and the credentials, so each retry attempt gets its own deadline
// and a fresh token, and outside nothing that should run once per call.
type ClientSlot int

// Client pipeline slots, outer to inner.
const (
	// ClientSlotTelemetry holds tracing and metrics instrumentation.
	ClientSlotTelemetry ClientSlot = iota
	// ClientSlotRequestID forwards the request identifier to the callee.
	ClientSlotRequestID
	// ClientSlotErrorMapping turns the callee's failure into the error the caller sees.
	ClientSlotErrorMapping
	// ClientSlotResilience holds retries, circuit breakers and hedging.
	ClientSlotResilience
	// ClientSlotDeadline bounds one attempt.
	ClientSlotDeadline
	// ClientSlotAuth attaches the credentials for one attempt.
	ClientSlotAuth
	// ClientSlotUser is the innermost position, for anything application-specific.
	ClientSlotUser
)

// String returns the slot's name as used in errors and logs.
func (s ClientSlot) String() string {
	names := [...]string{"telemetry", "request_id", "error_mapping", "resilience", "deadline", "auth", "user"}
	if s < 0 || int(s) >= len(names) {
		return fmt.Sprintf("client_slot(%d)", int(s))
	}
	return names[s]
}

// ClientSlots is the pipeline of a client module.
type ClientSlots = SlotsOf[ClientSlot]

// ClientSlotValue is one built entry of a ClientSlots pipeline.
type ClientSlotValue = SlotValueOf[ClientSlot]
