package fiberserver_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

const (
	trailHeader = "X-Trail"
	problemJSON = "application/problem+json"
	healthPath  = "/health"
	signupPath  = "/signup"

	codeInvalidArgument = "INVALID_ARGUMENT"
)

var errForeign = errors.New("driver: no rows")

type reply struct {
	status      int
	contentType string
	trail       string
	body        string
	problem     problem
}

type problem struct {
	Type          string `json:"type"`
	Title         string `json:"title"`
	Status        int    `json:"status"`
	Detail        string `json:"detail"`
	Code          string `json:"code"`
	InvalidParams []struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"invalid_params"`
}

type signup struct {
	Email string `json:"email" validate:"required,email"`
}

func newServer(options ...fiberserver.Option) *fiberserver.Module {
	listen := func(c *fiberserver.Config) {
		c.Host = loopbackHost
		c.Port = 0
	}

	return fiberserver.NewModule(append([]fiberserver.Option{listen}, options...)...)
}

func call(t *testing.T, m *fiberserver.Module, method, path, body string) reply {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+testkit.WaitForAddr(t, m).String()+path, strings.NewReader(body))
	testza.AssertNil(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	testza.AssertNil(t, err)
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)

	r := reply{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), trail: resp.Header.Get(trailHeader), body: string(raw)}
	if r.contentType == problemJSON {
		testza.AssertNil(t, json.Unmarshal(raw, &r.problem))
	}

	return r
}

// mark is a plain fiber middleware that records that it ran.
func mark(name string) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Append(trailHeader, name)
		return c.Next()
	}
}

func reject(status int, message string) fiber.Handler {
	return func(fiber.Ctx) error { return fiber.NewError(status, message) }
}

func routes(register func(app *fiber.App)) fiberserver.Option {
	return fiberserver.WithRouter(register)
}

func okRoute(app *fiber.App) {
	app.Get("/", func(c fiber.Ctx) error { return c.SendString("ok") })
}

func failingRoute(err error) fiberserver.Option {
	return routes(func(app *fiber.App) {
		app.Get("/", func(fiber.Ctx) error { return err })
	})
}

func signupRoute(app *fiber.App) {
	app.Post(signupPath, func(c fiber.Ctx) error {
		var dto signup
		if err := c.Bind().Body(&dto); err != nil {
			return err //nolint:wrapcheck // the validator's AppError must reach the error handler unchanged
		}
		return c.SendString("ok")
	})
}

func TestSlots_RunInSlotOrderNotOptionOrder(t *testing.T) {
	t.Parallel()

	m := newServer(
		routes(func(app *fiber.App) {
			app.Use(mark("router"))
			okRoute(app)
		}),
		fiberserver.WithSlot(fiberserver.SlotUser, mark("user")),
		fiberserver.WithSlot(fiberserver.SlotAuth, mark("auth-1")),
		fiberserver.WithSlot(fiberserver.SlotValidate, mark("validate")),
		fiberserver.WithSlot(fiberserver.SlotLimits, mark("limits")),
		fiberserver.WithSlot(fiberserver.SlotAuth, mark("auth-2")),
		fiberserver.WithSlot(fiberserver.SlotErrorBoundary, mark("boundary")),
		fiberserver.WithSlot(fiberserver.SlotRequestID, mark("request-id")),
	)
	testkit.NewRuntimeHarness(t, m)

	got := call(t, m, http.MethodGet, "/", "")
	testza.AssertEqual(t, http.StatusOK, got.status)
	testza.AssertEqual(t, "request-id, boundary, limits, auth-1, auth-2, validate, user, router", got.trail)
}

func TestSlots_ConstructorTakesDependenciesListedAfterTheModule(t *testing.T) {
	t.Parallel()

	m := newServer(
		routes(okRoute),
		fiberserver.WithSlot(fiberserver.SlotAuthz, func(g *greeting) (fiber.Handler, error) { return mark(g.msg), nil }),
	)
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newGreeting))

	testza.AssertEqual(t, greetingMsg, call(t, m, http.MethodGet, "/", "").trail)
}

func TestSlots_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(
		fiberserver.WithSlot(fiberserver.SlotAuth, func(_ *greeting) fiber.Handler { return mark("never") }),
	)

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "greeting")
}

func TestWithSlot_RejectsOtherShapes(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { fiberserver.WithSlot(fiberserver.SlotUser, "not middleware") })
	testza.AssertPanics(t, func() { fiberserver.WithSlot(fiberserver.SlotUser, func() int { return 1 }) })
	// An error handler is native to the error boundary slot only.
	testza.AssertPanics(t, func() { fiberserver.WithSlot(fiberserver.SlotUser, errfiber.ErrorHandler()) })
}

func TestReplaceSlot_DiscardsWhatTheSlotHeld(t *testing.T) {
	t.Parallel()

	m := newServer(
		routes(okRoute),
		fiberserver.WithSlot(fiberserver.SlotAuth, mark("discarded")),
		fiberserver.ReplaceSlot(fiberserver.SlotAuth, mark("own-1"), mark("own-2")),
		fiberserver.WithSlot(fiberserver.SlotAuth, mark("appended")),
		fiberserver.WithSlot(fiberserver.SlotUser, mark("emptied")),
		fiberserver.ReplaceSlot(fiberserver.SlotUser),
	)
	testkit.NewRuntimeHarness(t, m)

	testza.AssertEqual(t, "own-1, own-2, appended", call(t, m, http.MethodGet, "/", "").trail)
}

func TestReplaceSlot_ErrorBoundary(t *testing.T) {
	t.Parallel()

	teapot := func(c fiber.Ctx, err error) error {
		return c.Status(http.StatusTeapot).SendString("own: " + err.Error())
	}

	for name, option := range map[string]fiberserver.Option{
		"value":       fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary, teapot),
		"constructor": fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary, func(_ *greeting) fiber.ErrorHandler { return teapot }),
		"shorthand":   fiberserver.WithErrorHandler(teapot),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := newServer(failingRoute(apperrors.NotFound("gone")), option)
			testkit.NewRuntimeHarness(t, m, lakta.Provide(newGreeting))

			got := call(t, m, http.MethodGet, "/", "")
			testza.AssertEqual(t, http.StatusTeapot, got.status)
			testza.AssertEqual(t, "own: gone", got.body)
		})
	}
}

func TestReplaceSlot_EmptyErrorBoundaryLeavesFibersDefault(t *testing.T) {
	t.Parallel()

	m := newServer(failingRoute(apperrors.NotFound("gone")), fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary))
	testkit.NewRuntimeHarness(t, m)

	// fiber's default handler knows nothing of AppErrors: 500 and the bare message.
	got := call(t, m, http.MethodGet, "/", "")
	testza.AssertEqual(t, http.StatusInternalServerError, got.status)
	testza.AssertEqual(t, "gone", got.body)
}

func TestSlots_SecondErrorHandlerFailsInit(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(fiberserver.WithSlot(fiberserver.SlotErrorBoundary, errfiber.ErrorHandler()))

	err := lakta.InitModule(lakta.NewContext(t.Context()), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "error_boundary slot holds more than one fiber.ErrorHandler")
}

func TestWithRequiredSlots_FailsInitNamingTheEmptySlot(t *testing.T) {
	t.Parallel()

	for want, m := range map[string]*fiberserver.Module{
		"auth": fiberserver.NewModule(
			fiberserver.WithRequiredSlots(fiberserver.SlotAuth, fiberserver.SlotErrorBoundary, fiberserver.SlotValidate),
		),
		"error_boundary": fiberserver.NewModule(
			fiberserver.WithRequiredSlots(fiberserver.SlotErrorBoundary),
			fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary),
		),
	} {
		err := lakta.InitModule(lakta.NewContext(t.Context()), m)
		testza.AssertNotNil(t, err)
		// The built-in error handler and struct validator fill their slots.
		testza.AssertTrue(t, strings.HasSuffix(err.Error(), "required pipeline slots are empty: "+want), err.Error())
	}

	filled := fiberserver.NewModule(
		fiberserver.WithRequiredSlots(fiberserver.SlotAuth),
		fiberserver.WithSlot(fiberserver.SlotAuth, mark("auth")),
	)
	testza.AssertNil(t, lakta.InitModule(lakta.NewContext(t.Context()), filled))
}

func TestErrorBoundary_Renders(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err    error
		status int
		code   string
		detail string
	}{
		"app error":    {apperrors.AlreadyExists("taken"), http.StatusConflict, "ALREADY_EXISTS", "taken"},
		"native error": {fiber.NewError(http.StatusNotAcceptable, "cannot serve that"), http.StatusNotAcceptable, codeInvalidArgument, "cannot serve that"},
		"wrapped":      {errors.Join(fiber.ErrGone), http.StatusInternalServerError, "INTERNAL", "internal error"},
		"foreign":      {errForeign, http.StatusInternalServerError, "INTERNAL", "internal error"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := newServer(failingRoute(tt.err))
			testkit.NewRuntimeHarness(t, m)

			got := call(t, m, http.MethodGet, "/", "")
			testza.AssertEqual(t, tt.status, got.status)
			testza.AssertEqual(t, problemJSON, got.contentType)
			testza.AssertEqual(t, tt.status, got.problem.Status)
			testza.AssertEqual(t, tt.code, got.problem.Code)
			testza.AssertEqual(t, "urn:lakta:error:"+tt.code, got.problem.Type)
			testza.AssertEqual(t, tt.detail, got.problem.Detail)
		})
	}
}

func TestErrorBoundary_LimiterRejectionKeepsItsStatus(t *testing.T) {
	t.Parallel()

	m := newServer(
		routes(okRoute),
		fiberserver.WithSlot(fiberserver.SlotLimits, reject(http.StatusTooManyRequests, "rate limit exceeded")),
	)
	testkit.NewRuntimeHarness(t, m)

	got := call(t, m, http.MethodGet, "/", "")
	testza.AssertEqual(t, http.StatusTooManyRequests, got.status)
	testza.AssertEqual(t, "RESOURCE_EXHAUSTED", got.problem.Code)
	testza.AssertEqual(t, "rate limit exceeded", got.problem.Detail)
	testza.AssertEqual(t, "Too Many Requests", got.problem.Title)
}

func TestErrorBoundary_FrameworkErrorsKeepTheirStatus(t *testing.T) {
	t.Parallel()

	m := newServer(routes(okRoute))
	testkit.NewRuntimeHarness(t, m)

	missing := call(t, m, http.MethodGet, "/nowhere", "")
	testza.AssertEqual(t, http.StatusNotFound, missing.status)
	testza.AssertEqual(t, "NOT_FOUND", missing.problem.Code)

	wrongMethod := call(t, m, http.MethodDelete, "/", "")
	testza.AssertEqual(t, http.StatusMethodNotAllowed, wrongMethod.status)
	testza.AssertEqual(t, http.StatusMethodNotAllowed, wrongMethod.problem.Status)
}

func TestErrorBoundary_MapperFromDIRendersForeignError(t *testing.T) {
	t.Parallel()

	mappers := func() *apperrors.Mappers {
		return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
			if errors.Is(err, errForeign) {
				return apperrors.NotFound("no such row"), true
			}
			return nil, false
		})
	}

	// The built-in handler and one rebuilt from the add-on both take them.
	for _, m := range []*fiberserver.Module{
		newServer(failingRoute(errForeign)),
		newServer(failingRoute(errForeign), fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary, errfiber.New())),
	} {
		testkit.NewRuntimeHarness(t, m, lakta.Provide(mappers))

		got := call(t, m, http.MethodGet, "/", "")
		testza.AssertEqual(t, http.StatusNotFound, got.status)
		testza.AssertEqual(t, "NOT_FOUND", got.problem.Code)
		testza.AssertEqual(t, "no such row", got.problem.Detail)
	}
}

func TestErrorBoundary_RecoveredPanicIsOpaqueAndLoggedOnce(t *testing.T) {
	t.Parallel()

	// A panic is a crash whatever its value: an AppError in it is not the answer.
	for _, value := range []any{"db password is hunter2", apperrors.NotFound("db password is hunter2")} {
		logs := &syncBuffer{}
		m := newServer(routes(func(app *fiber.App) {
			app.Get("/", func(fiber.Ctx) error { panic(value) })
		}))
		testkit.NewRuntimeHarness(t, loggerModule(logs), m)

		got := call(t, m, http.MethodGet, "/", "")
		testza.AssertEqual(t, http.StatusInternalServerError, got.status)
		testza.AssertEqual(t, "INTERNAL", got.problem.Code)
		testza.AssertEqual(t, "internal error", got.problem.Detail)
		testza.AssertNotContains(t, got.body, "hunter2")

		// The boundary's line is the only one about the panic, and it has the value and the stack.
		lines := logs.lines(t, "http request failed")
		testza.AssertLen(t, lines, 1)
		testza.AssertEqual(t, "ERROR", lines[0].Level)
		testza.AssertEqual(t, "INTERNAL", lines[0].ErrorCode)
		testza.AssertContains(t, string(lines[0].Error), "panic in http handler: db password is hunter2")
		testza.AssertContains(t, string(lines[0].Error), "TestErrorBoundary_RecoveredPanicIsOpaqueAndLoggedOnce")
		testza.AssertEqual(t, 1, logs.mentions("hunter2"))
	}
}

func TestWithDefaults_ErrorHandlerOrValidatorBesideAFilledSlotFailsInit(t *testing.T) {
	t.Parallel()

	handler := func(c fiber.Ctx, _ error) error { return c.SendStatus(http.StatusTeapot) }

	for want, defaults := range map[string]fiber.Config{
		"WithDefaults sets fiber.Config.ErrorHandler, which the error_boundary slot would replace: " +
			"set it with WithErrorHandler or ReplaceSlot(error_boundary, ...) instead": {ErrorHandler: handler},
		"WithDefaults sets fiber.Config.StructValidator, which the validate slot would replace: " +
			"set it with WithStructValidator or ReplaceSlot(validate, ...) instead": {StructValidator: stubValidator{}},
	} {
		err := lakta.InitModule(lakta.NewContext(t.Context()), fiberserver.NewModule(fiberserver.WithDefaults(defaults)))
		testza.AssertNotNil(t, err)
		testza.AssertContains(t, err.Error(), want)
	}

	// With the slots emptied the defaults are fiber's to use.
	m := newServer(
		fiberserver.WithDefaults(fiber.Config{ErrorHandler: handler, StructValidator: stubValidator{}}),
		fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary),
		fiberserver.ReplaceSlot(fiberserver.SlotValidate),
		failingRoute(errForeign),
	)
	testkit.NewRuntimeHarness(t, m)

	testza.AssertEqual(t, http.StatusTeapot, call(t, m, http.MethodGet, "/", "").status)
}

func TestValidate_BuiltInValidatesBoundBodies(t *testing.T) {
	t.Parallel()

	m := newServer(routes(signupRoute))
	testkit.NewRuntimeHarness(t, m)

	testza.AssertEqual(t, http.StatusOK, call(t, m, http.MethodPost, signupPath, `{"email":"a@b.com"}`).status)

	got := call(t, m, http.MethodPost, signupPath, `{"email":"nope"}`)
	testza.AssertEqual(t, http.StatusBadRequest, got.status)
	testza.AssertEqual(t, "VALIDATION", got.problem.Code)
	testza.AssertEqual(t, 1, len(got.problem.InvalidParams))
	testza.AssertEqual(t, "email", got.problem.InvalidParams[0].Name)
}

type stubValidator struct{ err error }

func (s stubValidator) Validate(any) error { return s.err }

func TestValidate_ReplacedOrEmptied(t *testing.T) {
	t.Parallel()

	own := stubValidator{err: apperrors.InvalidArgument("own validator")}

	tests := map[string]struct {
		option fiberserver.Option
		status int
	}{
		"replaced":  {fiberserver.ReplaceSlot(fiberserver.SlotValidate, own), http.StatusBadRequest},
		"shorthand": {fiberserver.WithStructValidator(own), http.StatusBadRequest},
		"emptied":   {fiberserver.ReplaceSlot(fiberserver.SlotValidate), http.StatusOK},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			m := newServer(routes(signupRoute), tt.option)
			testkit.NewRuntimeHarness(t, m)

			got := call(t, m, http.MethodPost, signupPath, `{"email":"nope"}`)
			testza.AssertEqual(t, tt.status, got.status)
			if tt.status != http.StatusOK {
				testza.AssertEqual(t, "own validator", got.problem.Detail)
			}
		})
	}
}

func TestHealthPath_SkipsLimitsAndAuthAndCannotBeShadowed(t *testing.T) {
	t.Parallel()

	withHealth := func(c *fiberserver.Config) { c.HealthPath = healthPath }

	guarded := newServer(
		withHealth,
		routes(okRoute),
		fiberserver.WithSlot(fiberserver.SlotRequestID, mark("request-id")),
		fiberserver.WithSlot(fiberserver.SlotAuth, reject(http.StatusUnauthorized, "authentication required")),
		fiberserver.WithSlot(fiberserver.SlotAuthz, reject(http.StatusForbidden, "permission denied")),
	)
	shed := newServer(
		withHealth,
		routes(okRoute),
		fiberserver.WithSlot(fiberserver.SlotLimits, reject(http.StatusServiceUnavailable, "overloaded")),
	)
	shadowed := newServer(
		withHealth,
		routes(func(app *fiber.App) {
			app.Use(reject(http.StatusUnauthorized, "router-level guard"))
			app.All("/*", func(c fiber.Ctx) error { return c.SendStatus(http.StatusTeapot) })
		}),
	)

	for m, other := range map[*fiberserver.Module]int{
		guarded:  http.StatusUnauthorized,
		shed:     http.StatusServiceUnavailable,
		shadowed: http.StatusUnauthorized,
	} {
		testkit.NewRuntimeHarness(t, health.NewModule(func(c *health.Config) { c.ComponentName = healthComponent }), m)

		testza.AssertEqual(t, http.StatusOK, call(t, m, http.MethodGet, healthPath, "").status)
		testza.AssertEqual(t, other, call(t, m, http.MethodGet, "/", "").status)
	}

	// The slots outside recovery still see the probe.
	testza.AssertEqual(t, "request-id", call(t, guarded, http.MethodGet, healthPath, "").trail)
}

func TestPanicGuard_HoldsWithoutTheRecoverySlot(t *testing.T) {
	t.Parallel()

	m := newServer(
		fiberserver.ReplaceSlot(fiberserver.SlotRecovery),
		routes(func(app *fiber.App) {
			app.Get("/", func(fiber.Ctx) error { panic("db password is hunter2") })
		}),
	)
	testkit.NewRuntimeHarness(t, m)

	// With nothing in the recovery slot the panic reaches the module's own
	// guard: the request fails, the process and the next request do not.
	for range 2 {
		got := call(t, m, http.MethodGet, "/", "")
		testza.AssertEqual(t, http.StatusInternalServerError, got.status)
		testza.AssertNotContains(t, got.body, "hunter2")
	}
}
