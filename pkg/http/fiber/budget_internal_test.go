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
// not move it. Telemetry has its own budget below. Today the three are 22, 29 and 42: the joined context (7), the request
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

// What the telemetry slot adds per request while no SDK is installed, which
// is what a service pays for every request it does not sample. Today it is 11:
// naming the procedure (4, see below; a slot further in that names it too then
// gets it free), pkg/telemetry starting and ending the call (6) and the open
// call kept for the error handler (1).
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Telemetry(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const budget = 12

	without, with := benchHandler(t, nil, ReplaceSlot(SlotTelemetry)), benchHandler(t, nil)

	for _, req := range benchRequests() {
		added := allocsPerRequest(with, req) - allocsPerRequest(without, req)
		testza.AssertTrue(t, added <= budget, "%s: telemetry adds %v allocations per request, budget %v", req.name, added, budget)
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
