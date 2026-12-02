// Package grpcclient provides a lakta module for gRPC client connections.
//
// Default client keepalive parameters are applied: ClientParameters{Time 30s,
// Timeout 20s, PermitWithoutStream false}.
//
// Every call runs through the client pipeline, the slots of lakta.ClientSlot
// in their declared order. By default the telemetry slot holds the otelgrpc
// stats handler, the request ID slot forwards the ID of the request being
// served (lakta.RequestID) as x-request-id metadata, and the deadline slot
// caps unary calls at max_deadline (30s). WithSlot adds to a slot, ReplaceSlot
// replaces or empties one and WithRequiredSlots fails Init when one is empty:
//
//	grpcclient.NewModule(
//		grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream")),
//		grpcclient.ReplaceSlot(lakta.ClientSlotRequestID),
//	)
//
// Resilience sits outside the deadline and auth slots, so each retry attempt
// gets its own deadline and fresh credentials.
package grpcclient
