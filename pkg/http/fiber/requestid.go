package fiberserver

import (
	"strings"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/oklog/ulid/v2"
)

// RequestIDHeader carries the request ID in requests and responses.
const RequestIDHeader = "X-Request-Id"

// requestIDLocal keys the request ID in c.Locals, for the error handler:
// the request context it sees is the one from before this slot.
type requestIDLocal struct{}

// newRequestID accepts an inbound X-Request-Id only when it is a UUID or ULID
// (anything else could smuggle log-injection payloads), otherwise generates a
// ULID. The ID goes into the request context (read it with lakta.RequestID),
// the context logger and the response, whoever ends up writing its body.
func newRequestID() fiber.Handler {
	return func(c fiber.Ctx) error {
		id := resolveRequestID(c.Get(RequestIDHeader))

		c.Set(RequestIDHeader, id)
		c.Locals(requestIDLocal{}, id)
		c.SetContext(lakta.WithRequestID(c.Context(), id))

		return c.Next()
	}
}

func resolveRequestID(inbound string) string {
	if validRequestID(inbound) {
		// fiber reuses the header's memory for the next request, and the ID
		// outlives this one in whatever the handler started with its context.
		return strings.Clone(inbound)
	}
	return ulid.Make().String()
}

func validRequestID(s string) bool {
	if len(s) == 36 { //nolint:mnd // canonical UUID text length
		_, err := uuid.Parse(s)
		return err == nil
	}
	_, err := ulid.ParseStrict(s)
	return err == nil
}
