package fiberserver

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// proceduresState keys an app's procedureTable in its fiber State.
const proceduresState = "lakta.fiberserver.procedures"

// procedureLocal keys the route a request was resolved to in c.Locals.
type procedureLocal struct{}

// Procedure names what a request asks for: the method and the pattern of its
// route as registered, group prefixes included ("GET /orders/:id"). It is the
// name in the access log and the one authorization rules are keyed by. ok is
// false when no route serves the request.
//
// Middleware in a slot runs before routing reaches the request's own route, so
// c.Route() is not that route yet. Procedure finds it: the first route
// registered for the method whose pattern matches the path, which is the one
// fiber runs. The answer is kept for the rest of the request, so every slot
// and the access log name the same route. It works on any fiber.App. A
// constraint added with app.RegisterCustomConstraint is not applied here: a
// path it turns away is still named by that route.
//
// A HEAD request for a pattern that has a GET route is named as that GET.
// fiber answers HEAD from the GET handlers unless the app registers a HEAD
// route of its own, and either way it is the same resource without the body,
// so one rule covers both. A HEAD route without a GET is its own procedure.
// The access log keeps the method the request came with.
func Procedure(c fiber.Ctx) (string, bool) {
	route := routeOf(c)
	if route == nil {
		return "", false
	}

	return route.procedure, true
}

type procedureRoute struct {
	pattern   string
	procedure string
	// constant is the text every path the pattern matches starts with, in any
	// case and without the slash a pattern may end in.
	constant string
}

// mayMatch rules a route out without parsing its pattern, which
// RoutePatternMatch does on every call.
func (r *procedureRoute) mayMatch(path string) bool {
	return len(path) >= len(r.constant) && strings.EqualFold(path[:len(r.constant)], r.constant)
}

type procedureTable struct {
	handlers uint32
	config   fiber.Config
	byMethod map[string][]*procedureRoute
}

// routeOf returns the route c is heading for, nil when there is none.
func routeOf(c fiber.Ctx) *procedureRoute {
	if route, ok := c.Locals(procedureLocal{}).(*procedureRoute); ok {
		return route
	}

	app := c.App()

	// Rebuilt when routes were registered since: the handler count only grows.
	stored, _ := app.State().Get(proceduresState)
	table, _ := stored.(*procedureTable)
	if table == nil || table.handlers != app.HandlersCount() {
		table = newProcedureTable(app)
		app.State().Set(proceduresState, table)
	}

	// fiber routes on the path without its trailing slashes unless routing is
	// strict; RoutePatternMatch only does that to the pattern.
	path := c.Path()
	if trimmed := strings.TrimRight(path, "/"); !table.config.StrictRouting && trimmed != "" {
		path = trimmed
	}

	var found *procedureRoute
	for _, route := range table.byMethod[c.Method()] {
		if route.mayMatch(path) && fiber.RoutePatternMatch(path, route.pattern, table.config) {
			found = route
			break
		}
	}

	c.Locals(procedureLocal{}, found)

	return found
}

func newProcedureTable(app *fiber.App) *procedureTable {
	table := &procedureTable{handlers: app.HandlersCount(), config: app.Config(), byMethod: make(map[string][]*procedureRoute)}

	routes := app.GetRoutes(true)
	served := servedByGet(routes)
	for _, route := range routes {
		constant := route.Path
		if i := strings.IndexAny(constant, `:*+\`); i >= 0 {
			constant = constant[:i]
		}

		table.byMethod[route.Method] = append(table.byMethod[route.Method], &procedureRoute{
			pattern:   route.Path,
			procedure: procedureMethod(route, served) + " " + route.Path,
			constant:  strings.TrimRight(constant, "/"),
		})
	}

	return table
}

// servedByGet returns the patterns that have a GET route.
func servedByGet(routes []fiber.Route) map[string]bool {
	patterns := make(map[string]bool)
	for _, route := range routes {
		if route.Method == fiber.MethodGet {
			patterns[route.Path] = true
		}
	}

	return patterns
}

// procedureMethod is the method a route's procedure is named with: GET for a
// HEAD route whose pattern has a GET route.
func procedureMethod(route fiber.Route, servedByGet map[string]bool) string {
	if route.Method == fiber.MethodHead && servedByGet[route.Path] {
		return fiber.MethodGet
	}

	return route.Method
}
