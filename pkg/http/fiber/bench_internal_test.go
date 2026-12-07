package fiberserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

const (
	benchBare     = "bare"
	benchDefaults = "defaults"
	benchClientIP = "203.0.113.7"
)

type benchUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type benchSignup struct {
	Name  string `json:"name"  validate:"required,min=2"`
	Email string `json:"email" validate:"required,email"`
}

// benchRequest is one request shape the benchmarks send.
type benchRequest struct {
	name   string
	method string
	path   string
	body   string
	status int
	fails  bool
}

func benchRequests() []benchRequest {
	return []benchRequest{
		{name: "get", method: fiber.MethodGet, path: "/users/42", status: fiber.StatusOK},
		{
			name: "post", method: fiber.MethodPost, path: "/users",
			body: `{"name":"Ada Lovelace","email":"ada@example.com"}`, status: fiber.StatusCreated,
		},
		{name: "fail", method: fiber.MethodGet, path: "/missing/42", status: fiber.StatusNotFound, fails: true},
	}
}

// benchRoutes registers the handlers every variant serves, the bare app included.
func benchRoutes(app *fiber.App) {
	app.Get("/users/:id", func(c fiber.Ctx) error {
		return c.JSON(benchUser{ID: c.Params("id"), Name: "Ada"})
	})
	app.Post("/users", func(c fiber.Ctx) error {
		var in benchSignup
		if err := c.Bind().Body(&in); err != nil {
			return err //nolint:wrapcheck // the validator's AppError must reach the error handler unchanged
		}
		return c.Status(fiber.StatusCreated).JSON(benchUser{ID: "43", Name: in.Name})
	})
	app.Get("/missing/:id", func(fiber.Ctx) error { return apperrors.NotFound("user not found") })
}

// formattingLogger writes nowhere but still formats: with slog.DiscardHandler
// every level is off, and the cost of the access log, of the failure line and
// of the logger the request ID is added to would not show.
func formattingLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // slog.DiscardHandler would skip the formatting being measured
}

// benchVariant is the module under one set of options.
type benchVariant struct {
	name    string
	options []Option
	// logger defaults to formattingLogger.
	logger *slog.Logger
	// tracer is the global provider the telemetry slot falls back to with
	// none in DI; nil is the no-op one.
	tracer oteltrace.TracerProvider
	// plainErrors marks a variant without the problem+json error handler.
	plainErrors bool
}

func benchVariants() []benchVariant {
	everyDefault := []Slot{SlotTelemetry, SlotRequestID, SlotAccessLog, SlotErrorBoundary, SlotRecovery, SlotValidate}

	variants := []benchVariant{
		{name: benchDefaults},
		{name: "defaults-otel-unsampled", tracer: sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))},
		// Recorded and dropped: no processor is registered.
		{name: "defaults-otel-sampled", tracer: sdktrace.NewTracerProvider()},
		{name: "defaults-log-off", logger: slog.New(slog.DiscardHandler)},
	}

	none := make([]Option, 0, len(everyDefault))
	for _, slot := range everyDefault {
		variants = append(variants, benchVariant{
			name: "no-" + slot.String(), options: []Option{ReplaceSlot(slot)}, plainErrors: slot == SlotErrorBoundary,
		})
		none = append(none, ReplaceSlot(slot))
	}

	return append(variants,
		benchVariant{name: "no-defaults", options: none, plainErrors: true},
		// Empty by default: what turning default_deadline on adds.
		benchVariant{name: "with-deadline", options: []Option{func(c *Config) { c.DefaultDeadline = time.Minute }}},
	)
}

// benchHandler initializes a module the way the runtime does and returns its
// app's handler, so requests are served without a socket.
func benchHandler(tb testing.TB, logger *slog.Logger, options ...Option) fasthttp.RequestHandler {
	tb.Helper()

	if logger == nil {
		logger = formattingLogger()
	}

	ctx := slox.Into(lakta.NewContext(context.Background()), logger)
	m := NewModule(append([]Option{WithRouter(benchRoutes)}, options...)...)
	injectRuntimeCtx(m, ctx)
	testza.AssertNoError(tb, lakta.InitModule(ctx, m))

	return m.server.Handler()
}

func benchRequestCtx(method, path, body string) *fasthttp.RequestCtx {
	var req fasthttp.Request
	req.Header.SetMethod(method)
	req.Header.SetHost("bench.local")
	req.SetRequestURI(path)
	if body != "" {
		req.Header.SetContentType(fiber.MIMEApplicationJSON)
		req.SetBodyString(body)
	}

	fctx := &fasthttp.RequestCtx{}
	fctx.Init(&req, &net.TCPAddr{IP: net.ParseIP(benchClientIP), Port: 51234}, nil)

	return fctx
}

// serveOnce does between two requests what fasthttp does on a connection:
// fiber keeps the request context and c.Locals in the user values.
func serveOnce(handler fasthttp.RequestHandler, fctx *fasthttp.RequestCtx) {
	fctx.Response.Reset()
	fctx.ResetUserValues()
	handler(fctx)
}

// useTracerProvider sets the global provider the telemetry slot reads when
// it is built.
func useTracerProvider(b *testing.B, provider oteltrace.TracerProvider) {
	b.Helper()

	if provider == nil {
		provider = nooptrace.NewTracerProvider()
	}

	previous, propagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	// What the otel module installs by default.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	b.Cleanup(func() {
		otel.SetTracerProvider(previous)
		otel.SetTextMapPropagator(propagator)
	})
}

func runRequestBench(b *testing.B, handler fasthttp.RequestHandler, req benchRequest, status int) {
	b.Helper()

	fctx := benchRequestCtx(req.method, req.path, req.body)
	serveOnce(handler, fctx)
	testza.AssertEqual(b, status, fctx.Response.StatusCode())

	b.ReportAllocs()
	for b.Loop() {
		serveOnce(handler, fctx)
	}
}

// BenchmarkRequest serves three requests (a GET with a route parameter and a
// JSON answer, a POST that binds and validates JSON, a handler that fails with
// NOT_FOUND) on a plain fiber app, on the module as it comes, and on the module
// with one default slot emptied at a time.
func BenchmarkRequest(b *testing.B) {
	for _, req := range benchRequests() {
		b.Run(req.name+"/"+benchBare, func(b *testing.B) {
			app := fiber.New()
			benchRoutes(app)

			status := req.status
			if req.fails {
				status = fiber.StatusInternalServerError // fiber's own handler knows no AppError
			}
			runRequestBench(b, app.Handler(), req, status)
		})

		for _, variant := range benchVariants() {
			b.Run(req.name+"/"+variant.name, func(b *testing.B) {
				useTracerProvider(b, variant.tracer)

				status := req.status
				if req.fails && variant.plainErrors {
					status = fiber.StatusInternalServerError
				}
				runRequestBench(b, benchHandler(b, variant.logger, variant.options...), req, status)
			})
		}
	}
}

func benchProcedureApp(routes int) *fiber.App {
	app := fiber.New()
	for i := range routes {
		app.Get(benchProcedurePattern(i), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	}

	return app
}

func benchProcedurePattern(i int) string {
	return "/api/v1/resource" + strconv.Itoa(i) + "/:id"
}

func benchProcedurePath(i int) string {
	return "/api/v1/resource" + strconv.Itoa(i) + "/42"
}

// BenchmarkProcedure resolves the route pattern of a request, which every slot
// that names the procedure (auth, authorization, limits) pays once per request,
// against what fiber's own router pays to serve the same request.
func BenchmarkProcedure(b *testing.B) {
	for _, routes := range []int{5, 50, 500} {
		app := benchProcedureApp(routes)
		handler := app.Handler()

		for _, target := range []struct {
			name  string
			index int
		}{{"first", 0}, {"last", routes - 1}} {
			name := "routes=" + strconv.Itoa(routes) + "/" + target.name
			fctx := benchRequestCtx(fiber.MethodGet, benchProcedurePath(target.index), "")

			b.Run(name+"/procedure", func(b *testing.B) {
				c := app.AcquireCtx(fctx)
				defer app.ReleaseCtx(c)

				b.ReportAllocs()
				for b.Loop() {
					fctx.ResetUserValues() // the answer is kept for the rest of a request
					if _, ok := Procedure(c); !ok {
						b.Fatal("no procedure")
					}
				}
			})

			b.Run(name+"/fiber-serves", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					serveOnce(handler, fctx)
				}
			})
		}
	}
}
