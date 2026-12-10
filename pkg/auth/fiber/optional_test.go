package authfiber_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/MarvinJWendt/testza"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/gofiber/fiber/v3"
)

type resolvedKey struct{}

// resolving puts what it resolved into the context. Its AuthorizeMessage
// refuses everything: fiber must never ask it.
type resolving struct{}

func (resolving) Authorize(context.Context, string) error {
	return apperrors.Internal("Authorize was called instead of AuthorizeContext")
}

func (resolving) AuthorizeContext(ctx context.Context, procedure string) (context.Context, error) {
	if procedure == statusProcedure {
		return ctx, apperrors.PermissionDenied(denied)
	}
	return context.WithValue(ctx, resolvedKey{}, "resolved "+procedure), nil
}

func (resolving) AuthorizeMessage(context.Context, string, any) error {
	return apperrors.Internal("fiber asked AuthorizeMessage")
}

func resolvedHandler(c fiber.Ctx) error {
	v, _ := c.Context().Value(resolvedKey{}).(string)
	return c.SendString(v) //nolint:wrapcheck // test handler
}

func TestAuthzMiddleware_ContextAuthorizerSetsTheRequestContext(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(authfiber.AuthzMiddleware(resolving{}))
	app.Get("/orders/:id", resolvedHandler)
	app.Get(statusPath, resolvedHandler)

	status, body := do(t, app, orderPath, "")
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "resolved "+orderProcedure, body)

	status, _ = do(t, app, statusPath, "")
	testza.AssertEqual(t, fiber.StatusForbidden, status)
}

func TestWithAuthorizer_ContextAuthorizer(t *testing.T) {
	t.Parallel()

	server, _ := serve(t,
		authfiber.WithAuthorizer(resolving{}),
		fiberserver.WithRouter(func(app *fiber.App) { app.Get("/orders/:id", resolvedHandler) }),
	)

	status, body := request(t, server, http.MethodGet, orderPath, token(t, nil, nil))
	testza.AssertEqual(t, fiber.StatusOK, status)
	testza.AssertEqual(t, "resolved "+orderProcedure, body)
}
