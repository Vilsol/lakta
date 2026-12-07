// Package fiberserver provides a lakta module for HTTP servers using Fiber.
//
// The fiber settings worth tuning per deployment (timeouts, body limit, buffer
// sizes, proxy trust) are Config fields. Every other plain-data field of
// fiber.Config is a key of the native block, by the snake_case name of the
// field (native.strict_routing), and what configuration cannot hold, such as
// encoders, is set in code through WithDefaults(fiber.Config{...}).
//
// Cross-cutting behaviour lives in slots: named positions that run outer to
// inner in a fixed order before any route, whatever order the options were
// written in. The built-ins are the ones every lakta server transport ships:
//
//	SlotTelemetry      lakta's request metrics and server span (pkg/telemetry)
//	SlotRequestID      X-Request-Id: a UUID or ULID is kept, otherwise a ULID is generated
//	SlotAccessLog      one log line per finished request: procedure, code, duration_ms
//	SlotErrorBoundary  the problem+json error handler; a failed request is logged with its cause
//	SlotRecovery       panic to an opaque 500
//	SlotDeadline       default_deadline on the request context (off by default)
//	SlotValidate       struct-tag validation on c.Bind()
//
// Handlers read the request ID with lakta.RequestID; the client gets it back
// in the X-Request-Id response header, on error responses too. The access
// log's procedure is the method and the route pattern (GET /users/:id) and its
// code the HTTP status sent.
//
// WithSlot appends to a slot, ReplaceSlot replaces or empties one:
//
//	fiberserver.NewModule(
//		fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api")),
//		fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New()),
//		fiberserver.WithRouter(registerRoutes),
//	)
//
// The health route is registered between SlotRecovery and SlotLimits, so
// limits, the deadline and auth never apply to it and no router can shadow
// it. It is also left out of the access log and of telemetry.
package fiberserver
