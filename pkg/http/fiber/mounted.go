package fiberserver

import (
	"context"

	"github.com/gofiber/fiber/v3"
)

// MountedRoute is a procedure the routers registered on the app.
type MountedRoute struct {
	Method string
	// Path is the route pattern as registered, group prefixes included.
	Path string
}

// Procedure names the route as Procedure names a request for it and as the
// access log writes it: "GET /orders/:id".
func (r MountedRoute) Procedure() string {
	return r.Method + " " + r.Path
}

// MountedHook runs in Init after every router has registered its routes (the
// slots are built before the routers run, so slot owners learn the routes
// here). An error fails Init.
type MountedHook func(ctx context.Context, routes []MountedRoute) error

// WithMountedHook registers a hook that receives the procedures the app
// serves, each once: every route the routers registered, without middleware
// added with app.Use and without the module's own health route, which no slot
// from limits inwards sees. A HEAD route whose pattern has a GET route is that
// GET's procedure (see Procedure) and is not listed. Routes registered after
// Init, such as those of an app mounted with app.Use, are not known yet.
func WithMountedHook(fn MountedHook) Option {
	return func(m *Config) { m.MountedHooks = append(m.MountedHooks, fn) }
}

func (c *Config) mountedRoutes(app *fiber.App) []MountedRoute {
	routes := app.GetRoutes(true)
	served := servedByGet(routes)

	var mounted []MountedRoute
	seen := make(map[MountedRoute]bool)
	for _, route := range routes {
		if c.HealthPath != "" && route.Path == c.HealthPath && (route.Method == fiber.MethodGet || route.Method == fiber.MethodHead) {
			continue
		}

		procedure := MountedRoute{Method: procedureMethod(route, served), Path: route.Path}
		if !seen[procedure] {
			seen[procedure] = true
			mounted = append(mounted, procedure)
		}
	}

	return mounted
}
