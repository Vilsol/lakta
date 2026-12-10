// Package authfiber verifies bearer JWTs on fiber requests. New returns a
// constructor for the fiber server module's auth slot:
//
//	fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New(authfiber.WithPublic(isPublic)))
//
// Middleware is the same check as a plain fiber.Handler, for one route or
// group, or for a fiber.App that is not a lakta module:
//
//	admin := app.Group("/admin", authfiber.Middleware(reg))
//
// WithAuthorizer adds authorization to the fiber server module: one
// authz.Authorizer, such as an authz.Rules table, decides for every route, and
// a route without a rule fails startup. AuthzMiddleware is its plain
// form. An authorizer that also implements authz.ContextAuthorizer sets the
// request's context; an authz.MessageAuthorizer fails Init, since fiber has no
// message to ask it about: the handler decodes the body.
//
//	fiberserver.NewModule(authfiber.WithAuthorizer(authz.Rules{
//		"GET /orders/:id": authz.AnyScope("orders:read"),
//		"GET /admin/*":    authz.Role("admin"),
//		"GET /status":     authz.Public(),
//	}))
//
// Every failure returns an AppError that the module's error boundary renders
// as an opaque RFC 9457 problem+json 401/403. RequireScope and its siblings
// are per-route guards for the authenticated principal.
package authfiber

import (
	"slices"
	"strings"
	"sync"

	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/gofiber/fiber/v3"
)

const (
	authorizationHeader = "Authorization"
	bearerPrefix        = "Bearer "
	// unauthenticatedMessage matches the verifier's opaque 401 detail so every
	// authentication failure renders an identical body.
	unauthenticatedMessage = "authentication required"
	// forbiddenMessage is the opaque 403 detail for every authorization failure.
	forbiddenMessage = "permission denied"
)

type options struct {
	registry *verifier.Registry
	public   func(procedure string) bool
	optional bool
}

// Option configures the middleware.
type Option func(*options)

// WithRegistry uses reg instead of the *verifier.Registry from DI. It is for
// New: Middleware is given its registry directly.
func WithRegistry(reg *verifier.Registry) Option {
	return func(o *options) { o.registry = reg }
}

// WithPublic marks procedures that accept requests without a token. On fiber
// the procedure is the method and the route pattern as registered, group
// prefixes included: "GET /users/:id" (see fiberserver.Procedure; a HEAD
// request is asked about as the GET of its pattern). fn is asked once per
// procedure, not per request. A request that matches no route is never
// public, and a token that is present but invalid is rejected on public
// routes too.
func WithPublic(fn func(procedure string) bool) Option {
	return func(o *options) { o.public = fn }
}

// WithOptional lets every request through: a valid token still stashes its
// Principal, a missing or invalid one leaves the request anonymous. Guard the
// routes that need a caller with RequireScope and its siblings.
func WithOptional() Option {
	return func(o *options) { o.optional = true }
}

// New returns a constructor for fiberserver.WithSlot(fiberserver.SlotAuth, ...)
// of the middleware Middleware builds. Its *verifier.Registry parameter makes
// the fiber module depend on the verifier, wherever the two are listed; with
// WithRegistry the constructor takes no parameters.
func New(opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registry != nil {
		return func() fiber.Handler { return Middleware(o.registry, opts...) }
	}

	return func(reg *verifier.Registry) fiber.Handler { return Middleware(reg, opts...) }
}

// Middleware extracts the bearer token, verifies it against reg and stashes
// the *verifier.Principal in the request context; a missing or invalid token
// is an opaque 401. It takes the options New takes.
//
// It is the plain form of New, for a router that authenticates one route or
// group. The fiber server module's error boundary renders the AppError it
// returns; a fiber.App built by hand needs errfiber.ErrorHandler for that.
func Middleware(reg *verifier.Registry, opts ...Option) fiber.Handler {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	public := &publicProcedures{fn: o.public}

	return func(c fiber.Ctx) error {
		token, ok := bearerToken(c)
		if !ok {
			if o.optional || public.match(c) {
				return c.Next()
			}
			return verifier.Reject(verifier.ReasonMissing, nil)
		}

		p, err := reg.Verify(c.Context(), token)
		if err != nil {
			if o.optional {
				return c.Next()
			}
			return err //nolint:wrapcheck // verifier returns a renderable AppError; must pass through unwrapped
		}

		c.SetContext(verifier.ContextWithPrincipal(c.Context(), p))

		return c.Next()
	}
}

// publicProcedures answers whether the route a request is heading for is
// public, asking fn once per procedure.
type publicProcedures struct {
	fn    func(procedure string) bool
	asked sync.Map
}

func (p *publicProcedures) match(c fiber.Ctx) bool {
	if p.fn == nil {
		return false
	}

	procedure, ok := fiberserver.Procedure(c)
	if !ok {
		return false
	}

	if answer, ok := p.asked.Load(procedure); ok {
		public, _ := answer.(bool)
		return public
	}

	public := p.fn(procedure)
	p.asked.Store(procedure, public)

	return public
}

// RequireScope guards a route: 403 when the ctx Principal lacks scope, 401 when
// there is no Principal. It relies on New or Middleware having run first.
func RequireScope(scope string) fiber.Handler {
	return requirePrincipal(func(p *verifier.Principal) bool { return p.HasScope(scope) })
}

// RequireRole is the role equivalent of RequireScope.
func RequireRole(role string) fiber.Handler {
	return requirePrincipal(func(p *verifier.Principal) bool { return p.HasRole(role) })
}

// RequireAny passes when the Principal holds ANY of the scopes; 403 otherwise.
func RequireAny(scopes ...string) fiber.Handler {
	return requirePrincipal(func(p *verifier.Principal) bool {
		return slices.ContainsFunc(scopes, p.HasScope)
	})
}

// RequireAll passes only when the Principal holds ALL of the scopes.
func RequireAll(scopes ...string) fiber.Handler {
	return requirePrincipal(func(p *verifier.Principal) bool {
		for _, s := range scopes {
			if !p.HasScope(s) {
				return false
			}
		}
		return true
	})
}

// requirePrincipal builds a guard that 401s without a Principal and 403s when
// check fails.
func requirePrincipal(check func(*verifier.Principal) bool) fiber.Handler {
	return func(c fiber.Ctx) error {
		p, ok := verifier.PrincipalFrom(c.Context())
		if !ok {
			return apperrors.Unauthenticated(unauthenticatedMessage)
		}
		if !check(p) {
			return apperrors.PermissionDenied(forbiddenMessage)
		}
		return c.Next()
	}
}

// bearerToken pulls the token from an "Authorization: Bearer <token>" header.
func bearerToken(c fiber.Ctx) (string, bool) {
	header := c.Get(authorizationHeader)
	if len(header) <= len(bearerPrefix) || !strings.EqualFold(header[:len(bearerPrefix)], bearerPrefix) {
		return "", false
	}
	return header[len(bearerPrefix):], true
}
