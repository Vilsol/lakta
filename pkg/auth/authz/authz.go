// Package authz decides whether a caller may call a procedure, the same way on
// every server transport.
//
// An [Authorizer] is what a server's authorization slot runs. [Rules] is the
// built-in one: a table from procedure to requirement, written next to the
// service wiring. A policy engine of any kind is an Authorizer too.
//
// An Authorizer may also implement the optional interfaces below; the servers
// look for them once, when the authorizer is built. [Coverage] and
// [PublicProcedures] are asked at startup and by the authentication slot;
// [ContextAuthorizer] hands the handler a context of the authorizer's making;
// [MessageAuthorizer] sees the request messages on gRPC and Connect.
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

// ContextAuthorizer is implemented by an Authorizer that has something to hand
// the handler, such as the principal it resolved. When an authorizer
// implements it, the servers call AuthorizeContext instead of Authorize, and
// what runs after the authorizer (the validate and user slots of a server
// module, then the handler) runs with the context it returns. It returns ctx, or a context derived from it, and the same
// errors Authorize does; on an error the context is ignored.
type ContextAuthorizer interface {
	AuthorizeContext(ctx context.Context, procedure string) (context.Context, error)
}

// MessageAuthorizer is implemented by an Authorizer whose answer depends on
// the request, such as a field naming the resource the caller must hold a
// role at. On gRPC and Connect, once the call is authorized, AuthorizeMessage
// is called with the request message of a unary call before the handler runs,
// and with every message a streaming handler receives, before the handler
// sees it; an error refuses the call. ctx is the one AuthorizeContext
// returned, when the authorizer is a ContextAuthorizer. The validate slot runs
// after the authorizer, so msg is not validated yet.
//
// fiber never calls it: a fiber handler decodes its own body, so there is no
// message before the handler runs. Check the body in the handler there.
type MessageAuthorizer interface {
	AuthorizeMessage(ctx context.Context, procedure string, msg any) error
}
