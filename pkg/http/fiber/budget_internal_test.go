package fiberserver

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

const budgetRuns = 200

func allocsPerRequest(handler fasthttp.RequestHandler, req benchRequest) float64 {
	fctx := benchRequestCtx(req.method, req.path, req.body)

	return testing.AllocsPerRun(budgetRuns, func() { serveOnce(handler, fctx) })
}

// What the module's own slots allocate per request on top of a plain fiber app
// serving the same handler, so a change in fiber or in the handler's JSON does
// not move it. Telemetry is left out: it is otelfiber's, and several times the
// rest. Today the three are 22, 29 and 42: the joined context (7), the request
// ID with its logger (14, most of it log/slog cloning the handler), the access
// log line (1), and on a failed request the failure line and the problem body.
// Raise one only for a change that buys something on every request.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Request(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	bare := fiber.New()
	benchRoutes(bare)

	plain, module := bare.Handler(), benchHandler(t, nil, ReplaceSlot(SlotTelemetry))

	budgets := map[string]float64{"get": 24, "post": 31, "fail": 45}
	for _, req := range benchRequests() {
		added := allocsPerRequest(module, req) - allocsPerRequest(plain, req)
		testza.AssertTrue(t, added <= budgets[req.name], "%s: the module adds %v allocations per request, budget %v", req.name, added, budgets[req.name])
	}
}

// Naming the procedure parses the route's pattern in fiber.RoutePatternMatch,
// which is where all of these come from; asking again in the same request
// reads the answer back and must stay free.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Procedure(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const routes = 50

	app := benchProcedureApp(routes)
	app.Handler()

	fctx := benchRequestCtx(fiber.MethodGet, benchProcedurePath(0), "")
	c := app.AcquireCtx(fctx)
	defer app.ReleaseCtx(c)

	first := testing.AllocsPerRun(budgetRuns, func() {
		fctx.ResetUserValues()
		_, _ = Procedure(c)
	})
	testza.AssertTrue(t, first <= 5, "naming a procedure allocates %v times, budget 5", first)

	again := testing.AllocsPerRun(budgetRuns, func() { _, _ = Procedure(c) })
	testza.AssertEqual(t, 0.0, again)
}
