// Package grpcserver provides a lakta module for running gRPC servers.
//
// Keepalive defaults (connection idle 5m, ping every 2h with a 20s timeout,
// clients may ping every 30s) are settings under the keepalive config block.
//
// Cross-cutting behaviour runs in slots: named positions in a fixed outer to
// inner order, each holding a list of entries, where an entry is the unary
// and stream interceptor of one concern (Interceptors). The request context
// is first joined with the runtime's, then the slots run:
//
//	SlotTelemetry      one span and one measurement per call (pkg/telemetry)
//	SlotRequestID      x-request-id metadata: a UUID or ULID is kept, otherwise a ULID is generated
//	SlotAccessLog      one log line per finished call: procedure, code, duration_ms
//	SlotErrorBoundary  errgrpc: AppError, status and foreign errors to a gRPC status
//	SlotRecovery       panic to INTERNAL
//	SlotLimits         (empty)
//	SlotDeadline       default_deadline and max_deadline for unary calls (both off by default)
//	SlotAuth           (empty)
//	SlotAuthz          (empty)
//	SlotValidate       valgrpc: protovalidate over request messages
//	SlotUser           WithUnaryInterceptor, WithStreamInterceptor
//
// Handlers read the request ID with lakta.RequestID; the client gets it back
// in the response headers, on failed calls too. Calls to the module's own
// health service (health_check) are left out of telemetry and the access log
// and bypass the limits, deadline, auth and authz slots.
//
// WithSlot appends to a slot, ReplaceSlot replaces or empties one, and
// WithRequiredSlots fails startup when a slot does not cover both RPC kinds.
package grpcserver
