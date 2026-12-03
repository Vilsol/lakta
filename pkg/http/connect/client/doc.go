// Package connectclient provides an outbound Connect client [Module] for
// service-to-service calls: SPIFFE mTLS (via a TLS provider such as
// spiffe.ClientTLS(serverID)), explicit per-call credentials, propagation of
// request ID, trace context and the verified client IP, a capped deadline, and
// downstream failures returned as *apperrors.DownstreamError.
//
// Every call must choose its credentials on ctx:
//
//	connectclient.AsUser(ctx)          // forward the inbound user's token; fails without one
//	connectclient.AsService(ctx)       // client-credentials token of this service
//	connectclient.WithToken(ctx, raw)  // an explicit token (tools, smoke tests)
//
// A call without a choice fails before dialing.
//
// Each of those behaviours except the client IP is the default of one slot of
// the client pipeline (lakta.ClientSlot): telemetry, request ID, error
// mapping, deadline and auth, in that order, with the empty resilience slot
// between error mapping and deadline so each retry attempt gets its own
// deadline and credentials. WithSlot adds to a slot, ReplaceSlot replaces or
// empties one and WithRequiredSlots fails Init when one is empty:
//
//	connectclient.NewModule(
//		connectclient.WithSlot(lakta.ClientSlotResilience, resconnect.NewClient("upstream")),
//		connectclient.ReplaceSlot(lakta.ClientSlotErrorMapping),
//	)
//
// A failed call is a *DownstreamError (pkg/errors) carrying the downstream's
// code, message, reason, domain, metadata and field violations. Returned
// unchanged from a handler it is UNAVAILABLE or INTERNAL to this service's
// caller, never the downstream's answer; branch with apperrors.DownstreamCode
// and pass the answer on with apperrors.Forward. connect.CodeOf(err) still
// works. Two failures are not a DownstreamError: a call that failed because
// the caller's own context ended matches context.DeadlineExceeded or
// context.Canceled, and one a slot of this pipeline rejected with an AppError
// (the credentials, a circuit breaker) is returned as that AppError.
package connectclient
