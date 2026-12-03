package errfiber_test

import (
	"errors"
	"net"
	"testing"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

var errBenchPlain = errors.New("connection reset by peer")

// BenchmarkErrorHandler renders a failed request: with fiber's own error
// handler and with the problem+json one, for an AppError, for one carrying
// field violations and for an error that is not an AppError.
func BenchmarkErrorHandler(b *testing.B) {
	notFound := apperrors.NotFound("note not found").WithReason("NOTE_NOT_FOUND")
	invalid := apperrors.Validation("validation failed").WithField("user.email", "email").WithField("user.name", "min")

	handlers := []struct {
		name    string
		handler fiber.ErrorHandler
	}{
		{"bare", fiber.DefaultErrorHandler},
		{"errfiber", errfiber.ErrorHandler()},
	}

	for _, c := range []struct {
		name string
		err  error
	}{
		{"app-error", notFound},
		{"validation", invalid},
		{"plain-error", errBenchPlain},
	} {
		for _, h := range handlers {
			b.Run(h.name+"/"+c.name, func(b *testing.B) {
				app := fiber.New(fiber.Config{ErrorHandler: h.handler})
				app.Get("/", func(fiber.Ctx) error { return c.err })
				serve := app.Handler()

				var req fasthttp.Request
				req.Header.SetMethod(fiber.MethodGet)
				req.SetRequestURI("/")

				fctx := &fasthttp.RequestCtx{}
				fctx.Init(&req, &net.TCPAddr{IP: net.IPv4zero}, nil)

				b.ReportAllocs()
				for b.Loop() {
					// fasthttp does this between two requests: c.Locals lives in the user values.
					fctx.Response.Reset()
					fctx.ResetUserValues()
					serve(fctx)
				}
			})
		}
	}
}
