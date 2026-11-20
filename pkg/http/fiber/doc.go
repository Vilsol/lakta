// Package fiberserver provides a lakta module for HTTP servers using Fiber.
//
// The fiber settings worth tuning per deployment (timeouts, body limit, buffer
// sizes, proxy trust) are Config fields; everything else in fiber.Config is set
// in code through WithDefaults(fiber.Config{...}).
package fiberserver
