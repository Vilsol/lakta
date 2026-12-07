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
	apperrors "github.com/Vilsol/lakta/pkg/errors"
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
		return apperrors.NotFound("user not found")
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
		return apperrors.Validation("invalid").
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
		return apperrors.NotFound("nope")
	})
	_, body := doRequest(t, app)

	_, present := body["invalid_params"]
	testza.AssertFalse(t, present)
}

func TestErrorHandlerInternalIsOpaque(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return apperrors.Internal("db password is hunter2")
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
		return apperrors.InvalidArgument("bad input")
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
			return fiber.NewError(status, "said by the handler")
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

func TestErrorHandlerWrappedFiberErrorIsInternal(t *testing.T) {
	t.Parallel()

	// Under a wrap it is some other call's failure, not this service's answer.
	app := newApp(func(_ fiber.Ctx) error {
		return fmt.Errorf("lookup SECRET: %w", fiber.NewError(fiber.StatusNotFound, "said by someone else"))
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, http.StatusInternalServerError, resp.StatusCode)
	testza.AssertEqual(t, "INTERNAL", body["code"])
	testza.AssertEqual(t, "internal error", body["detail"])
}

func TestErrorHandlerRendersReasonDomainAndMetadata(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return apperrors.NotFound("note 7 not found").WithReason("NOTE_NOT_FOUND").WithDomain("notes").WithMeta("note_id", "7")
	})
	_, body := doRequest(t, app)

	testza.AssertEqual(t, "NOT_FOUND", body["code"])
	testza.AssertEqual(t, "NOTE_NOT_FOUND", body["reason"])
	testza.AssertEqual(t, "notes", body["domain"])
	testza.AssertEqual(t, map[string]any{"note_id": "7"}, body["metadata"])
}

func TestErrorHandlerOmitsUnsetExtensionMembers(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		// A reason that only repeats the code says nothing the code does not.
		return apperrors.NotFound("nope").WithReason("NOT_FOUND")
	})
	_, body := doRequest(t, app)

	for _, member := range []string{"reason", "domain", "metadata"} {
		_, present := body[member]
		testza.AssertFalse(t, present, member)
	}
}

func TestErrorHandlerInternalSendsNothingButTheCode(t *testing.T) {
	t.Parallel()

	for _, internal := range []*apperrors.AppError{
		apperrors.Internal("ledger corrupt").WithReason("LEDGER_CORRUPT").WithDomain("billing").WithMeta("shard", "db-7").WithField("f", "d"),
		apperrors.New("MY_CUSTOM", "custom message").WithMeta("shard", "db-7"),
	} {
		app := newApp(func(_ fiber.Ctx) error { return internal })
		resp, body := doRequest(t, app)

		testza.AssertEqual(t, http.StatusInternalServerError, resp.StatusCode)
		testza.AssertEqual(t, map[string]any{
			"type":   "urn:lakta:error:INTERNAL",
			"title":  "Internal Server Error",
			"status": float64(http.StatusInternalServerError),
			"detail": "internal error",
			"code":   "INTERNAL",
		}, body)
	}
}

func TestErrorHandlerRendersCancellationAsClientClosedRequest(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return fmt.Errorf("query users: %w", context.Canceled)
	})
	resp, body := doRequest(t, app)

	testza.AssertEqual(t, 499, resp.StatusCode)
	testza.AssertEqual(t, "Client Closed Request", body["title"])
	testza.AssertEqual(t, "CANCELED", body["code"])
	testza.AssertEqual(t, "canceled", body["detail"])
}

func TestErrorHandlerUnparsableRequestIsInvalidArgument(t *testing.T) {
	t.Parallel()

	type note struct {
		Title string `json:"title"`
		Stars int    `json:"stars"`
	}

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Post("/", func(c fiber.Ctx) error {
		var body note
		if err := c.Bind().Body(&body); err != nil {
			return fmt.Errorf("read note: %w", err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})

	for _, sent := range []string{`{"title": `, `{"stars": "five"}`} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(sent))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		testza.AssertNoError(t, err)
		raw, err := io.ReadAll(resp.Body)
		testza.AssertNoError(t, err)

		var body map[string]any
		testza.AssertNoError(t, json.Unmarshal(raw, &body))

		testza.AssertEqual(t, http.StatusBadRequest, resp.StatusCode)
		testza.AssertEqual(t, "INVALID_ARGUMENT", body["code"])
		// The parser's own text names Go types, so it is not sent.
		testza.AssertEqual(t, "malformed request body", body["detail"])
	}
}

func TestCodeIsTheRenderedCode(t *testing.T) {
	t.Parallel()

	var seen []apperrors.Code
	record := func(render fiber.ErrorHandler) fiber.ErrorHandler {
		return func(c fiber.Ctx, err error) error {
			renderErr := render(c, err)
			seen = append(seen, errfiber.Code(c))
			return renderErr
		}
	}

	// 400 is three codes; only the handler knows which one it rendered.
	ours := fiber.New(fiber.Config{ErrorHandler: record(errfiber.ErrorHandler())})
	ours.Get("/", func(_ fiber.Ctx) error { return apperrors.Validation("invalid") })
	doRequest(t, ours)

	// Another handler's response is named by its status.
	theirs := fiber.New(fiber.Config{ErrorHandler: record(func(c fiber.Ctx, _ error) error {
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{})
	})})
	theirs.Get("/", func(_ fiber.Ctx) error { return apperrors.Validation("invalid") })
	doRequest(t, theirs)

	testza.AssertEqual(t, []apperrors.Code{apperrors.CodeValidation, apperrors.CodeNotFound}, seen)
}

// The response of an internal failure no longer says why it failed; the
// request's telemetry learns it from the outcome.
func TestErrorHandlerReportsTheOutcome(t *testing.T) {
	t.Parallel()

	failure := apperrors.Internal("ledger is unreachable").WithCause(errors.New("connection refused"))

	var outcome *lakta.Outcome
	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler()})
	app.Use(func(c fiber.Ctx) error {
		var ctx context.Context
		ctx, outcome = lakta.WithOutcome(c.Context())
		c.SetContext(ctx)

		return c.Next()
	})
	app.Get("/", func(fiber.Ctx) error { return failure })

	_, body := doRequest(t, app)
	testza.AssertEqual(t, "internal error", body["detail"])

	testza.AssertEqual(t, string(apperrors.CodeInternal), outcome.Code)
	testza.AssertErrorIs(t, outcome.Err, failure)
}

func TestErrorHandlerAppErrorWinsOverItsCause(t *testing.T) {
	t.Parallel()

	app := newApp(func(_ fiber.Ctx) error {
		return apperrors.NotFound("user not found").WithCause(fiber.ErrBadGateway)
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

func noRows(err error) (*apperrors.AppError, bool) {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return apperrors.NotFound("no such row"), true
	}
	return nil, false
}

func TestErrorHandlerWithMappers(t *testing.T) {
	t.Parallel()

	app := fiber.New(fiber.Config{ErrorHandler: errfiber.ErrorHandler(errfiber.WithMappers(apperrors.NewMappers(noRows)))})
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
	lakta.ProvideValue(provided, apperrors.NewMappers(noRows))
	testza.AssertEqual(t, http.StatusNotFound, render(provided, fromDI))

	given := lakta.NewConstructor(errfiber.New(errfiber.WithMappers(apperrors.NewMappers(noRows))))
	testza.AssertEqual(t, 0, len(given.OptionalDependencies()))
	testza.AssertEqual(t, http.StatusNotFound, render(empty, given))
}
