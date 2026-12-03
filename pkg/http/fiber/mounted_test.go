package fiberserver_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

const orderProcedure = "GET /orders/:id"

func noContent(c fiber.Ctx) error {
	return c.SendStatus(http.StatusNoContent) //nolint:wrapcheck // test handler
}

func healthModule() *health.Module {
	return health.NewModule(func(c *health.Config) { c.ComponentName = healthComponent })
}

func TestWithMountedHook_ReceivesTheProceduresTheRoutersRegistered(t *testing.T) {
	t.Parallel()

	var mounted []string
	m := newServer(
		func(c *fiberserver.Config) { c.HealthPath = healthPath },
		fiberserver.WithSlot(fiberserver.SlotUser, func(c fiber.Ctx) error { return c.Next() }),
		routes(func(app *fiber.App) {
			app.Use("/orders", func(c fiber.Ctx) error { return c.Next() })
			app.Get("/orders/:id", noContent)
			app.Get("/orders/:id", noContent)
			// HEAD of a pattern that has a GET is the GET's procedure; one without is its own.
			app.Head("/orders/:id", noContent)
			app.Head("/probe", noContent)
			app.Group("/admin").Delete("/users/:id", noContent)
		}),
		routes(func(app *fiber.App) { app.Post("/orders", noContent) }),
		fiberserver.WithMountedHook(func(_ context.Context, routes []fiberserver.MountedRoute) error {
			for _, route := range routes {
				mounted = append(mounted, route.Procedure())
			}
			return nil
		}),
	)
	testkit.NewRuntimeHarness(t, healthModule(), m)

	slices.Sort(mounted)
	testza.AssertEqual(t, []string{"DELETE /admin/users/:id", orderProcedure, "HEAD /probe", "POST /orders"}, mounted)
}

func TestWithMountedHook_ErrorFailsInit(t *testing.T) {
	t.Parallel()

	errUncovered := errors.New("nobody wrote a rule")

	m := newServer(routes(okRoute), fiberserver.WithMountedHook(func(context.Context, []fiberserver.MountedRoute) error {
		return errUncovered
	}))

	err := testkit.NewRuntimeHarness(t, m).Shutdown()
	testza.AssertTrue(t, errors.Is(err, errUncovered))
	testza.AssertContains(t, err.Error(), "mounted-route hook failed")
}

// A slot runs before routing reaches the request's route and still learns the
// procedure, the one the access log then writes.
func TestProcedure_NamesTheRouteInASlotAsTheAccessLogDoes(t *testing.T) {
	t.Parallel()

	var (
		mu   sync.Mutex
		seen []string
	)
	record := func(c fiber.Ctx) error {
		procedure, ok := fiberserver.Procedure(c)
		if !ok {
			procedure = "none"
		}

		mu.Lock()
		seen = append(seen, c.Method()+" "+c.Path()+" = "+procedure)
		mu.Unlock()

		return c.Next()
	}

	logs := &syncBuffer{}
	m := newServer(
		func(c *fiberserver.Config) { c.HealthPath = healthPath },
		fiberserver.WithSlot(fiberserver.SlotAuthz, record),
		routes(func(app *fiber.App) {
			// The first route runs and passes on: the request is still named by it.
			app.Get("/orders/:id", func(c fiber.Ctx) error { return c.Next() })
			app.Get("/orders/*", noContent)
			app.Head("/probe", noContent)
		}),
	)
	testkit.NewRuntimeHarness(t, loggerModule(logs), m, healthModule())

	for _, request := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/orders/7", http.StatusNoContent},
		{http.MethodHead, "/orders/7", http.StatusNoContent},
		{http.MethodHead, "/probe", http.StatusNoContent},
		{http.MethodGet, "/nowhere", http.StatusNotFound},
		// The health route is ahead of the slot, for HEAD as for GET.
		{http.MethodGet, healthPath, http.StatusOK},
		{http.MethodHead, healthPath, http.StatusOK},
	} {
		testza.AssertEqual(t, request.status, call(t, m, request.method, request.path, "").status, request.method+" "+request.path)
	}

	testza.AssertEqual(t, []string{
		"GET /orders/7 = " + orderProcedure,
		"HEAD /orders/7 = " + orderProcedure,
		"HEAD /probe = HEAD /probe",
		"GET /nowhere = none",
	}, seen)

	lines := logs.accessLines(t)
	logged := make([]string, 0, len(lines))
	for _, line := range lines {
		logged = append(logged, line.Procedure)
	}
	// The log keeps the method of the request.
	testza.AssertEqual(t, []string{orderProcedure, "HEAD /orders/:id", "HEAD /probe", "GET /nowhere"}, logged)
}
