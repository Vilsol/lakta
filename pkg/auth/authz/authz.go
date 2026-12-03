// Package authz decides whether a caller may call a procedure, the same way on
// every server transport.
//
// An [Authorizer] is what a server's authorization slot runs. [Rules] is the
// built-in one: a table from procedure to requirement, written next to the
// service wiring. A policy engine of any kind is an Authorizer too.
//
// A procedure is named as the access log names it: "/pkg.Service/Method" on
// gRPC and Connect, "GET /orders/:id" (method and route pattern) on fiber.
package authz

import "context"

// Authorizer decides whether the caller in ctx may call procedure. It returns
// nil to allow the call and an error to refuse it: an apperrors.PermissionDenied
// for a caller who is known but not allowed, an apperrors.Unauthenticated for a
// call that needs a caller and has none. Read the caller with
// verifier.PrincipalFrom.
type Authorizer interface {
	Authorize(ctx context.Context, procedure string) error
}

// Coverage is implemented by an Authorizer that can tell, at startup, whether
// it has an answer for every procedure a server serves. The server calls it
// once with all of them, and an error fails Init: a procedure nobody wrote a
// rule for is then found at deploy, not by a caller.
type Coverage interface {
	Covers(ctx context.Context, procedures []string) error
}

// PublicProcedures is implemented by an Authorizer that knows which
// procedures take calls without a token; the authentication slot lets those
// through.
type PublicProcedures interface {
	IsPublic(procedure string) bool
}
