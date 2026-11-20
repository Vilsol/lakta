package actuator

import (
	"context"

	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
)

// maxProfileSeconds caps pprof CPU/trace profile durations to close the
// unbounded-?seconds= CPU-DoS vector. Not specified by the design; 30s chosen.
const maxProfileSeconds = 30

// warnInsecure logs what running without auth means. Without auth on a
// loopback bind the module starts, but sensitive endpoints reject every
// request (see authMiddleware). Without auth on a non-loopback bind
// Config.Validate refuses the config unless AllowInsecure is set, which is
// the case that reaches the last warning. show_values=when_authorized without
// auth fails closed like the sensitive endpoints do, so it warns too rather
// than failing validation.
func (m *Module) warnInsecure(ctx context.Context) {
	if m.config.Auth != nil {
		return
	}

	if m.config.ShowValues == ShowWhenAuthorized {
		slox.Warn(ctx, "actuator: show_values=when_authorized but no auth configured; every value stays masked")
	}

	if m.config.isLoopback() {
		slox.Warn(ctx, "actuator: no auth configured; sensitive endpoints (goroutine/pprof/vars/loggers) will reject all requests")
		return
	}

	slox.Warn(ctx, "actuator bound to non-loopback address without auth (allow_insecure=true)")
}

// authMiddleware returns the middleware gating sensitive endpoints. When no auth
// is configured it fails closed, rejecting every request with 401 (loopback is
// false comfort in containers). AllowInsecure never relaxes this for the
// sensitive routes — it only affects the non-loopback start refusal.
func (m *Module) authMiddleware() fiber.Handler {
	if m.config.Auth != nil {
		return m.config.Auth
	}

	return func(_ fiber.Ctx) error {
		return fiber.NewError(fiber.StatusUnauthorized, "actuator: authentication required")
	}
}

// authorizedKey is the request-local recording that the caller passed auth.
// Its type is unexported so a host app sharing the request (WithMount) cannot
// set it.
type authorizedKey struct{}

// markAuthorized is registered directly after an auth handler, so it runs only
// when that handler let the request through by calling c.Next().
func markAuthorized(c fiber.Ctx) error {
	c.Locals(authorizedKey{}, true)
	return c.Next() //nolint:wrapcheck // the endpoint handler's own error
}

// isAuthorized reports whether the request passed the module's auth.
func isAuthorized(c fiber.Ctx) bool {
	authorized, _ := c.Locals(authorizedKey{}).(bool)
	return authorized
}

// probeAuth runs the configured auth on an endpoint that answers everyone, to
// learn whether this caller may see unmasked values. An auth handler accepts by
// calling c.Next(), which reaches markAuthorized and then h; it rejects by
// returning without doing so, having written a response or returned an error.
// A rejection must not reach the client: the response is put back as it was,
// the error dropped, and h serves the caller unauthorized.
func (m *Module) probeAuth(h fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		before := newOf(c.Response())
		c.Response().CopyTo(before)

		err := m.config.Auth(c)
		if isAuthorized(c) {
			return err
		}

		before.CopyTo(c.Response())
		return h(c)
	}
}

// newOf allocates a zero value of what p points to. It lets probeAuth hold a
// response snapshot without importing fasthttp, which this module only
// requires indirectly.
func newOf[T any](_ *T) *T { return new(T) }

// clampProfileSeconds bounds a requested pprof profile duration to
// [1, maxProfileSeconds].
func clampProfileSeconds(requested int) int {
	if requested < 1 {
		return 1
	}
	if requested > maxProfileSeconds {
		return maxProfileSeconds
	}
	return requested
}
