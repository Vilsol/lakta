package fiberserver

import (
	"context"

	"github.com/gofiber/fiber/v3"
)

// newDeadline puts default_deadline on the request context of everything
// further in. It bounds handlers that watch their context: one that returns
// the context's error once the deadline passed is answered 504 by the error
// boundary. With no default_deadline the slot stays empty.
func newDeadline(cfg *Config) fiber.Handler {
	timeout := cfg.DefaultDeadline
	if timeout <= 0 {
		return nil
	}

	return func(c fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		c.SetContext(ctx)

		// The outer slots and the error handler still read c.Context(): leave
		// them its values on a context that is not already expired.
		defer func() {
			c.SetContext(context.WithoutCancel(c.Context()))
			cancel()
		}()

		return c.Next()
	}
}
