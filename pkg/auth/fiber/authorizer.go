package authfiber

import (
	"context"
	"errors"

	"github.com/Vilsol/lakta/pkg/auth/authz"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
)

const withAuthorizer = "authfiber.WithAuthorizer"

// WithAuthorizer makes the fiber server module ask one authorizer about every
// request. v is an authz.Authorizer, such as an authz.Rules table, or a
// constructor returning one whose parameters are resolved from DI at Init;
// either way the authorizer is built once.
//
// It appends New(opts...) to SlotAuth, appends AuthzMiddleware to
// SlotAuthz and registers a mounted hook; what those slots already hold stays
// and runs first. When the authorizer implements authz.PublicProcedures its
// IsPublic is the auth slot's WithPublic, set first so opts can override it.
// When it implements authz.Coverage, Init hands it every procedure the routers
// registered and fails on its error: with authz.Rules, a route without a rule
// does not start. The module's own health route passes no slot from limits
// inwards and needs no rule.
//
// An authz.MessageAuthorizer fails Init: fiber has no message to ask it about,
// so its message checks would silently not run.
//
// A nil v adds nothing; combine with fiberserver.WithRequiredSlots so a
// missing authorizer fails Init. A constructor that
// returns nil fails Init, as does replacing the authz slot afterwards:
// authentication without the authorization that was asked for is never
// what was meant.
func WithAuthorizer(v any, opts ...Option) fiberserver.Option {
	source := lakta.ConstructorFor[authz.Authorizer](withAuthorizer, v)

	return func(c *fiberserver.Config) {
		if len(source.Provides()) == 0 {
			return
		}

		a := &authorizer{}

		fiberserver.WithSlot(fiberserver.SlotAuth, New(append([]Option{WithPublic(a.isPublic)}, opts...)...))(c)
		c.Slots.Append(fiberserver.SlotAuthz, lakta.MapConstructor(source, func(built authz.Authorizer) (fiber.Handler, error) {
			if _, ok := built.(authz.MessageAuthorizer); ok {
				return nil, oops.Errorf("%s: the authorizer is an authz.MessageAuthorizer, and fiber never calls AuthorizeMessage: a fiber handler decodes "+
					"its own body. Check the body in the handler, and give this server an authorizer without that method; for one shared with a gRPC or "+
					"Connect server, a type that forwards its other methods", withAuthorizer)
			}

			a.built = built
			return AuthzMiddleware(built), nil
		}))
		fiberserver.WithMountedHook(a.covers)(c)
	}
}

// errUnnamed is the logged cause when a request has no procedure.
var errUnnamed = errors.New("no route names this request; behind an authorizer every handler must be a route, so that it has a rule")

// AuthzMiddleware asks a whether the caller may make the request, named
// by fiberserver.Procedure ("GET /orders/:id"), and returns its refusal
// unchanged. A request no route names has no procedure and is answered 404
// here, never passed on: nothing runs without a rule. That includes a handler
// mounted with app.Use (static files, a sub-app); mount it on a route
// (app.Get("/static/*", ...)) and give that route a rule.
//
// It is the plain form of WithAuthorizer's authz slot, for one route group or
// a fiber.App built by hand, after Middleware:
//
//	admin := app.Group("/admin", authfiber.Middleware(reg), authfiber.AuthzMiddleware(rules))
//
// Nothing checks here that every route has a rule, and Middleware learns the
// public procedures only through WithPublic(rules.IsPublic).
//
// When a is an authz.ContextAuthorizer and Authorize allowed the request, it
// calls AuthorizeContext, which may still refuse, and sets the context that
// returns on the request (c.Context()) for what runs next. An
// authz.MessageAuthorizer is never asked: a fiber handler decodes its own
// body, so the handler checks it.
func AuthzMiddleware(a authz.Authorizer) fiber.Handler {
	contextual, _ := a.(authz.ContextAuthorizer)

	return func(c fiber.Ctx) error {
		procedure, ok := fiberserver.Procedure(c)
		if !ok {
			// Refusing is the answer the router gives a path nothing serves,
			// and it is the safe one should naming ever disagree with routing.
			return apperrors.NotFound("not found").WithCause(errUnnamed)
		}

		if err := a.Authorize(c.Context(), procedure); err != nil {
			return err //nolint:wrapcheck // the authorizer's AppError must reach the error boundary unchanged
		}

		if contextual != nil {
			ctx, err := contextual.AuthorizeContext(c.Context(), procedure)
			if err != nil {
				return err //nolint:wrapcheck // the authorizer's AppError must reach the error boundary unchanged
			}
			if ctx != nil {
				c.SetContext(ctx)
			}
		}

		return c.Next()
	}
}

// authorizer is the one instance the auth slot, the authz slot and the mounted
// hook of a WithAuthorizer share. The authz slot's constructor builds it; the
// other two read it later, at the first request and at the end of Init.
type authorizer struct {
	built authz.Authorizer
}

func (a *authorizer) isPublic(procedure string) bool {
	public, ok := a.built.(authz.PublicProcedures)

	return ok && public.IsPublic(procedure)
}

func (a *authorizer) covers(ctx context.Context, routes []fiberserver.MountedRoute) error {
	// Authentication is in place by now; running on without the
	// authorization that was asked for would be the worst outcome.
	if a.built == nil {
		return oops.Errorf("%s: no authorizer was built: its constructor returned nil, or the authz slot was replaced after it", withAuthorizer)
	}

	coverage, ok := a.built.(authz.Coverage)
	if !ok {
		return nil
	}

	procedures := make([]string, 0, len(routes))
	for _, route := range routes {
		procedures = append(procedures, route.Procedure())
	}

	return coverage.Covers(ctx, procedures) //nolint:wrapcheck // the module names the hook; the error already names the procedures
}
