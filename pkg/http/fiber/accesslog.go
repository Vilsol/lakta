package fiberserver

import (
	"context"
	"log/slog"
	"strings"
	"time"

	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
)

// pendingAccessLog keys the unfinished log line of a failed request in c.Locals.
type pendingAccessLog struct{}

// unloggedRoute keys the mark of a request the access log leaves out in c.Locals.
type unloggedRoute struct{}

// unlogged keeps requests to h out of the built-in access log.
func unlogged(h fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Locals(unloggedRoute{}, true)
		return h(c)
	}
}

// newAccessLog logs each finished request at info level through the context
// logger, in the fields of the other transports so one log query covers them
// all: procedure (the method and the route pattern, or the path when no route
// matches it), code (the HTTP status sent) and duration_ms.
//
// Requests to the module's own health route are not logged, as on the gRPC
// server: probes arrive every few seconds and would bury the requests worth
// reading. The telemetry slot leaves them out too. A health route the
// application registers itself is logged like any other.
func newAccessLog() fiber.Handler {
	return func(c fiber.Ctx) error {
		ctx, start := c.Context(), time.Now()

		err := c.Next()

		switch {
		case c.Locals(unloggedRoute{}) != nil:
			return err //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
		case err == nil:
			logFinished(ctx, c, start)
			return nil
		}

		// The status of a failed request is the error handler's to choose, and
		// it runs once the error has left the pipeline: atBoundary writes
		// the line then. Rendering here instead would hide the error from the
		// slots further out.
		c.Locals(pendingAccessLog{}, func() { logFinished(ctx, c, start) })

		return err //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
	}
}

// atBoundary wraps the app's error handler, where a failed request leaves the
// pipeline. It logs the failure with its cause, which the response does not
// carry, in the fields of the other transports' failure lines, and finishes
// the access-log line and the request's telemetry with the status the handler
// rendered.
func atBoundary(render fiber.ErrorHandler) fiber.ErrorHandler {
	if render == nil {
		render = fiber.DefaultErrorHandler
	}

	return func(c fiber.Ctx, err error) error {
		// A slot that puts its own context back on the way out leaves one
		// that predates the request ID.
		if id, ok := c.Locals(requestIDLocal{}).(string); ok && lakta.RequestID(c.Context()) == "" {
			c.SetContext(lakta.WithRequestID(c.Context(), id))
		}

		renderErr := render(c, err)

		status := c.Response().StatusCode()
		level := slog.LevelWarn
		if status >= fiber.StatusInternalServerError {
			level = slog.LevelError
		}
		slox.LogAttrs(c.Context(), level, "http request failed",
			slog.String("procedure", c.Method()+" "+routePattern(c)),
			slog.Int("code", status),
			slog.String("error_code", string(errfiber.Code(c))),
			slog.Any("error", err))

		if finish, ok := c.Locals(pendingAccessLog{}).(func()); ok {
			finish()
		}

		// Last: the lines above belong to the request's span.
		endOpenCall(c, err)

		return renderErr
	}
}

func logFinished(ctx context.Context, c fiber.Ctx, start time.Time) {
	// The procedure is a new string per request; not built when nothing logs it.
	if !slox.Enabled(ctx, slog.LevelInfo) {
		return
	}

	slox.InfoAttrs(ctx, "finished http request",
		slog.String("procedure", c.Method()+" "+routePattern(c)),
		slog.Int("code", c.Response().StatusCode()),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()))
}

// routePattern names the route of a request by its pattern as registered, so
// the procedure's cardinality stays bounded. It is the pattern Procedure gave
// the slots when one of them asked. A request a slot answered before routing
// got to its route (shed, unauthenticated) has no matched route yet: the
// pattern is then the one of the route it was heading for.
func routePattern(c fiber.Ctx) string {
	if route, ok := c.Locals(procedureLocal{}).(*procedureRoute); ok && route != nil {
		return route.pattern
	}

	if c.Matched() {
		return c.Route().Path
	}

	if route := routeOf(c); route != nil {
		return route.pattern
	}

	// fiber reuses the path's memory for the next request; a log handler may keep the record longer.
	return strings.Clone(c.Path())
}
