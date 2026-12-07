// Package grpcclient provides a lakta module for gRPC client connections.
//
// Default client keepalive parameters are applied: ClientParameters{Time 30s,
// Timeout 20s, PermitWithoutStream false}.
//
// Every call runs through the client pipeline, the slots of lakta.ClientSlot
// in their declared order. By default the telemetry slot traces and measures
// each call, retries included, and sends the trace context to the callee
// (pkg/telemetry), the request ID slot forwards the ID of the request being
// served (lakta.RequestID) as x-request-id metadata, the error mapping slot
// returns a failed call as an *apperrors.DownstreamError and the deadline slot
// caps unary calls at max_deadline (30s). WithSlot adds to a slot, ReplaceSlot
// replaces or empties one and WithRequiredSlots fails Init when one is empty:
//
//	grpcclient.NewModule(
//		grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream")),
//		grpcclient.ReplaceSlot(lakta.ClientSlotRequestID),
//	)
//
// Resilience sits outside the deadline and auth slots, so each retry attempt
// gets its own deadline and fresh credentials, and inside error mapping, so it
// sees grpc-go's own status.
//
// A failed call is a *DownstreamError (pkg/errors) carrying the callee's code,
// message, reason, domain, metadata and field violations. Returned unchanged
// from a handler it is UNAVAILABLE or INTERNAL to this service's caller, never
// the callee's answer; branch with apperrors.DownstreamCode and pass the
// answer on with apperrors.Forward. status.Code(err) still works. A call that
// failed because the caller's own context ended is not a DownstreamError: it
// matches context.DeadlineExceeded or context.Canceled.
package grpcclient
