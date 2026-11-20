package errfiber_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	stderrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/recover"
)

func newApp(handler fiber.Handler) *fiber.App {
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Get("/", handler)
	return app
}

func doRequest(t *testing.T, app *fiber.App) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	body, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	var parsed map[string]any
	testza.AssertNoError(t, json.Unmarshal(body, &parsed))
	return resp, parsed
}

func TestErrorHandlerRendersAppError(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return stderrors.NotFound("user not found")
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusNotFound, resp.StatusCode)
	testza.AssertEqual(t, "application/problem+json", resp.Header.Get("Content-Type"))
	testza.AssertEqual(t, "urn:lakta:error:NOT_FOUND", body["type"])
	testza.AssertEqual(t, "NOT_FOUND", body["code"])
	testza.AssertEqual(t, float64(404), body["status"])
	testza.AssertEqual(t, "user not found", body["detail"])
	testza.AssertEqual(t, "Not Found", body["title"])
}

func TestErrorHandlerRendersValidationFields(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return stderrors.Validation("invalid").
			WithField("user.email", "required").
			WithField("user.age", "min")
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusBadRequest, resp.StatusCode)
	testza.AssertEqual(t, "urn:lakta:error:VALIDATION", body["type"])
	params, ok := body["invalid_params"].([]any)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 2, len(params))
	first, ok := params[0].(map[string]any)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, "user.email", first["name"])
	testza.AssertEqual(t, "required", first["reason"])
}

func TestErrorHandlerOmitsInvalidParamsWhenEmpty(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return stderrors.NotFound("nope")
	})
	_, body := doRequest(t, app)

	_, present := body["invalid_params"]
	testza.AssertFalse(t, present)
}

func TestErrorHandlerInternalIsOpaque(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return stderrors.Internal("db password is hunter2")
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusInternalServerError, resp.StatusCode)
	testza.AssertEqual(t, "internal error", body["detail"])
	testza.AssertEqual(t, "urn:lakta:error:INTERNAL", body["type"])
	testza.AssertNotContains(t, body["detail"], "hunter2")
}

func TestErrorHandlerMapsRawFiberError(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return fiber.NewError(fiber.StatusNotFound, "route missing")
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusNotFound, resp.StatusCode)
	testza.AssertEqual(t, "application/problem+json", resp.Header.Get("Content-Type"))
	testza.AssertEqual(t, "urn:lakta:error:NOT_FOUND", body["type"])
}

func TestErrorHandlerPlainErrorIsInternal(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return io.ErrUnexpectedEOF
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusInternalServerError, resp.StatusCode)
	testza.AssertEqual(t, "internal error", body["detail"])
	testza.AssertNotContains(t, body["detail"], "EOF")
}

func TestErrorHandlerNeverReflectsRequestBody(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Post("/", func(_ fiber.Ctx) error {
		return stderrors.InvalidArgument("bad input")
	})

	secret := "SUPER_SECRET_BODY_TOKEN"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(secret))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := app.Test(req)
	testza.AssertNoError(t, err)
	raw, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	testza.AssertNotContains(t, string(raw), secret)
}

func TestErrorHandlerRecoversPanic(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(recover.New())
	app.Get("/", func(_ fiber.Ctx) error {
		panic("db password is hunter2")
	})

	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusInternalServerError, resp.StatusCode)
	testza.AssertEqual(t, "application/problem+json", resp.Header.Get("Content-Type"))

	raw, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)
	testza.AssertNotContains(t, string(raw), "hunter2")

	var body map[string]any
	testza.AssertNoError(t, json.Unmarshal(raw, &body))
	testza.AssertEqual(t, "INTERNAL", body["code"])
	testza.AssertEqual(t, "urn:lakta:error:INTERNAL", body["type"])
	testza.AssertEqual(t, "internal error", body["detail"])
}

func TestErrorHandlerKeepsNativeStatusAndMessage(t *testing.T) {
	t.Parallel()

	tests := map[int]string{
		fiber.StatusBadRequest:            "INVALID_ARGUMENT",
		fiber.StatusMethodNotAllowed:      "FAILED_PRECONDITION",
		fiber.StatusConflict:              "ABORTED",
		fiber.StatusRequestEntityTooLarge: "INVALID_ARGUMENT",
		fiber.StatusTooManyRequests:       "RESOURCE_EXHAUSTED",
		fiber.StatusInternalServerError:   "INTERNAL",
		fiber.StatusServiceUnavailable:    "UNAVAILABLE",
		fiber.StatusGatewayTimeout:        "DEADLINE_EXCEEDED",
	}

	for status, code := range tests {
		app := newApp(func(_ fiber.Ctx) error {
			// Wrapped, as a handler that adds context would return it.
			return fmt.Errorf("handling: %w", fiber.NewError(status, "said by the handler"))
		})
		resp, body := doRequest(t, app)

		testza.AssertEqual(t, status, resp.StatusCode)
		testza.AssertEqual(t, "application/problem+json", resp.Header.Get("Content-Type"))
		testza.AssertEqual(t, float64(status), body["status"])
		testza.AssertEqual(t, http.StatusText(status), body["title"])
		testza.AssertEqual(t, "said by the handler", body["detail"])
		testza.AssertEqual(t, code, body["code"])
		testza.AssertEqual(t, "urn:lakta:error:"+code, body["type"])
	}
}

func TestErrorHandlerAppErrorWinsOverItsCause(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return stderrors.NotFound("user not found").WithCause(fiber.ErrBadGateway)
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusNotFound, resp.StatusCode)
	testza.AssertEqual(t, "user not found", body["detail"])
}

func TestErrorHandlerRendersDeadlineExceededAsGatewayTimeout(t *testing.T) {
	t.Parallel()

	app := newApp(func(c fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Context(), time.Nanosecond)
		defer cancel()
		<-ctx.Done()

		return fmt.Errorf("query users: %w", ctx.Err())
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusGatewayTimeout, resp.StatusCode)
	testza.AssertEqual(t, "DEADLINE_EXCEEDED", body["code"])
	testza.AssertEqual(t, "deadline exceeded", body["detail"])
	testza.AssertEqual(t, "urn:lakta:error:DEADLINE_EXCEEDED", body["type"])
}

func noRows(err error) (*stderrors.AppError, bool) {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return stderrors.NotFound("no such row"), true
	}
	return nil, false
}

func TestErrorHandlerWithMappers(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler(errfiber.WithMappers(stderrors.NewMappers(noRows)))})
	app.Get("/", func(_ fiber.Ctx) error { return io.ErrUnexpectedEOF })
	app.Get("/other", func(_ fiber.Ctx) error { return io.ErrShortWrite })

	resp, body := doRequest(t, app)
	testza.AssertEqual(t, http.StatusNotFound, resp.StatusCode)
	testza.AssertEqual(t, "NOT_FOUND", body["code"])
	testza.AssertEqual(t, "no such row", body["detail"])

	// Unmapped errors still fall back to an opaque INTERNAL.
	other, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/other", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusInternalServerError, other.StatusCode)
}

func TestNewTakesMappersFromDIUnlessGiven(t *testing.T) {
	t.Parallel()

	render := func(ctx context.Context, constructor lakta.Constructor) int {
		values, err := constructor.Call(ctx)
		testza.AssertNoError(t, err)
		handler, ok := lakta.As[fiber.ErrorHandler](values[0])
		testza.AssertTrue(t, ok)

		app := fiber.New(fiber.Config{ErrorHandler: handler})
		app.Get("/", func(_ fiber.Ctx) error { return io.ErrUnexpectedEOF })
		resp, _ := doRequest(t, app)
		return resp.StatusCode
	}

	fromDI := lakta.NewConstructor(errfiber.New())
	testza.AssertEqual(t, 1, len(fromDI.OptionalDependencies()))

	empty := lakta.NewContext(t.Context())
	testza.AssertEqual(t, http.StatusInternalServerError, render(empty, fromDI))

	provided := lakta.NewContext(t.Context())
	lakta.ProvideValue(provided, stderrors.NewMappers(noRows))
	testza.AssertEqual(t, http.StatusNotFound, render(provided, fromDI))

	given := lakta.NewConstructor(errfiber.New(errfiber.WithMappers(stderrors.NewMappers(noRows))))
	testza.AssertEqual(t, 0, len(given.OptionalDependencies()))
	testza.AssertEqual(t, http.StatusNotFound, render(empty, given))
}
