// Package resfiber adapts named resilience policies into fiber v3 middleware.
// New returns a constructor for the fiber server module's limits slot:
//
//	fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api"))
//
// Retry policies re-run the handler chain, which is rarely safe server-side;
// prefer rate_limit, circuit_breaker, and timeout policies in middleware.
package resfiber

import (
	"errors"

	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
)

type options struct {
	registry *policy.Registry
}

// Option configures the middleware.
type Option func(*options)

// WithRegistry uses reg instead of the *policy.Registry from DI.
func WithRegistry(reg *policy.Registry) Option {
	return func(o *options) { o.registry = reg }
}

// New returns a constructor for fiberserver.WithSlot(fiberserver.SlotLimits, ...)
// of the middleware Middleware builds. Its *policy.Registry parameter makes the
// fiber module depend on the policy module, wherever the two are listed; with
// WithRegistry the constructor takes no parameters.
func New(policyName string, opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registry != nil {
		return func() (fiber.Handler, error) { return Middleware(o.registry, policyName) }
	}

	return func(reg *policy.Registry) (fiber.Handler, error) { return Middleware(reg, policyName) }
}

// Middleware runs the handler chain through the named policy, mapping policy
// rejections to HTTP status codes: rate limit to 429, bulkhead/adaptive-limiter
// overload to 503 with Retry-After, open circuit breaker to 503, timeout to 504.
// It is the direct form for a router that limits one route or group; use New
// for the module's limits slot.
func Middleware(reg *policy.Registry, policyName string) (fiber.Handler, error) {
	ex, err := reg.Executor(policyName)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to resolve resilience policy")
	}

	return func(c fiber.Ctx) error {
		err := ex.WithContext(c.Context()).RunWithExecution(func(_ failsafe.Execution[any]) error {
			return c.Next()
		})

		switch {
		case errors.Is(err, ratelimiter.ErrExceeded):
			return fiber.NewError(fiber.StatusTooManyRequests, "rate limit exceeded")
		case errors.Is(err, bulkhead.ErrFull), errors.Is(err, adaptivelimiter.ErrExceeded):
			c.Set(fiber.HeaderRetryAfter, "1")
			return fiber.NewError(fiber.StatusServiceUnavailable, "overloaded")
		case errors.Is(err, circuitbreaker.ErrOpen):
			return fiber.NewError(fiber.StatusServiceUnavailable, "circuit breaker open")
		case errors.Is(err, timeout.ErrExceeded):
			return fiber.NewError(fiber.StatusGatewayTimeout, "request timed out")
		default:
			return err //nolint:wrapcheck // handler errors pass through for fiber's error handler
		}
	}, nil
}
