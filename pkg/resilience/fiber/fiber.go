// Package resfiber adapts named resilience policies into fiber v3 middleware.
// New returns a constructor for the fiber server module's limits slot:
//
//	fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api"))
//
// Middleware is the same check as a plain fiber.Handler, for one route or
// group, or for a fiber.App that is not a lakta module.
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

// Middleware runs the handler chain through the named policy. A rejection by
// the policy is returned as the AppError policy.Rejection gives it: rate limit
// and bulkhead or adaptive-limiter overload are RESOURCE_EXHAUSTED (429),
// overload with a Retry-After header, an open circuit breaker is UNAVAILABLE
// (503) and a timeout is DEADLINE_EXCEEDED (504). Other errors pass through.
//
// It is the plain form of New, for a router that limits one route or group.
// The fiber server module's error boundary renders the AppError; a fiber.App
// built by hand needs errfiber.ErrorHandler for that.
func Middleware(reg *policy.Registry, policyName string) (fiber.Handler, error) {
	ex, err := reg.Executor(policyName)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to resolve resilience policy")
	}

	return func(c fiber.Ctx) error {
		err := ex.WithContext(c.Context()).RunWithExecution(func(_ failsafe.Execution[any]) error {
			return c.Next()
		})

		rejected, ok := policy.Rejection(err)
		if !ok {
			return err //nolint:wrapcheck // handler errors pass through for the error boundary
		}

		// Shed load clears as soon as a request in flight finishes.
		if errors.Is(err, bulkhead.ErrFull) || errors.Is(err, adaptivelimiter.ErrExceeded) {
			c.Set(fiber.HeaderRetryAfter, "1")
		}

		return rejected
	}, nil
}
