package authfiber_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/gofiber/fiber/v3"
)

type resolvedKey struct{}

// resolving is an authorizer that refuses statusProcedure in Authorize and
// puts what it resolved into the context.
type resolving struct{}

func (resolving) Authorize(_ context.Context, procedure string) error {
	if procedure == statusProcedure {
		return apperrors.PermissionDenied(denied)
	}
	return nil
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == statusProcedure {
		return ctx, apperrors.Internal("AuthorizeContext was asked about a request Authorize refused")
	}
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

// contextOnly allows every request and answers AuthorizeContext with what it holds.
type contextOnly struct {
	ctx context.Context //nolint:containedctx // the answer under test
	err error
}

func (contextOnly) Authorize(context.Context, string) error { return nil }

func (c contextOnly) AuthorizeContext(context.Context, string) (context.Context, error) {
	return c.ctx, c.err
}

// messaging has a message check, which fiber cannot run.
type messaging struct{}

func (messaging) Authorize(context.Context, string) error { return nil }

func (messaging) AuthorizeMessage(context.Context, string, any) error {
	return apperrors.Internal("fiber asked AuthorizeMessage")
}

func resolvedHandler(c fiber.Ctx) error {
	v, _ := c.Context().Value(resolvedKey{}).(string)
	return c.SendString(v) //nolint:wrapcheck // test handler
}

func resolvedRoutes(app *fiber.App) {
	app.Get("/orders/:id", resolvedHandler)
	app.Get(statusPath, resolvedHandler)
	app.Get("/admin/reports", resolvedHandler)
}

func plainApp(a authz.Authorizer) *fiber.App {
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(authfiber.AuthzMiddleware(a))
	resolvedRoutes(app)

	return app
}

func TestAuthzMiddleware_ContextAuthorizerSetsTheRequestContext(t *testing.T) {
	t.Parallel()

	app := plainApp(resolving{})

	status, body := do(t, app, orderPath, "")
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "resolved "+orderProcedure, body)

	// Authorize runs first, and its refusal is the answer.
	status, _ = do(t, app, statusPath, "")
	testza.AssertEqual(t, fiber.StatusForbidden, status)
}

func TestAuthzMiddleware_AuthorizeContextMayRefuseAndNilKeepsTheContext(t *testing.T) {
	t.Parallel()

	status, _ := do(t, plainApp(contextOnly{err: apperrors.PermissionDenied(denied)}), orderPath, "")
	testza.AssertEqual(t, fiber.StatusForbidden, status)

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(context.WithValue(c.Context(), resolvedKey{}, "the caller's"))
		return c.Next()
	})
	app.Use(authfiber.AuthzMiddleware(contextOnly{}))
	resolvedRoutes(app)

	status, body := do(t, app, orderPath, "")
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "the caller's", body)
}

// The plain form has no startup to fail, so there a message check is never asked.
func TestAuthzMiddleware_NeverAsksAMessageAuthorizer(t *testing.T) {
	t.Parallel()

	status, _ := do(t, plainApp(messaging{}), orderPath, "")
	testza.AssertEqual(t, fiber.StatusOK, status)
}

func TestWithAuthorizer_ContextAuthorizer(t *testing.T) {
	t.Parallel()

	server, _ := serve(t, authfiber.WithAuthorizer(resolving{}), fiberserver.WithRouter(resolvedRoutes))

	status, body := request(t, server, http.MethodGet, orderPath, token(t, nil, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "resolved "+orderProcedure, body)

	status, _ = request(t, server, http.MethodGet, statusPath, token(t, nil, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
}

// tenant is a rule table that also hands the handler something.
type tenant struct{ authz.Rules }

func (tenant) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func TestWithAuthorizer_RulesStayInForceBesideAuthorizeContext(t *testing.T) {
	t.Parallel()

	server, _ := serve(t, authfiber.WithAuthorizer(tenant{orderRules()}), fiberserver.WithRouter(resolvedRoutes))

	status, body := request(t, server, http.MethodGet, orderPath, token(t, []string{scopeOrders}, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "resolved "+orderProcedure, body)

	status, _ = request(t, server, http.MethodGet, orderPath, token(t, []string{scopeRead}, nil))
	testza.AssertEqual(t, fiber.StatusForbidden, status)
}

// fiber cannot run a message check, so a server given one does not start.
func TestWithAuthorizer_MessageAuthorizerFailsInit(t *testing.T) {
	t.Parallel()

	_, _, slice := start(t, nil, authfiber.WithAuthorizer(messaging{}), fiberserver.WithRouter(resolvedRoutes))
	err := slice.Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "authfiber.WithAuthorizer: the authorizer is an authz.MessageAuthorizer")
	testza.AssertContains(t, err.Error(), "Check the body in the handler")
}
