package fiberserver_test

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const (
	publicInstance = "public"
	transportFiber = "fiber"

	inboundTraceID = "0af7651916cd43dd8448eb211c80319c"
	inboundSpanID  = "b7ad6b7169203331"
	traceparent    = "00-" + inboundTraceID + "-" + inboundSpanID + "-01"

	ledgerProcedure    = "GET /ledger/:id"
	unmatchedProcedure = "GET (unmatched)"

	codeInternal = "INTERNAL"
	codeNotFound = "NOT_FOUND"

	ledgerFailure = "ledger is unreachable"
	exceptionName = "exception"
)

var errLedger = errors.New("pq: connection refused")

// probe is a module that provides the telemetry providers through DI, as the
// otel module does, and keeps what the server emits to them.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func newProbe() *probe {
	return &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
}

//nolint:ireturn // the interfaces the otel module provides
func (p *probe) Init() (trace.TracerProvider, metric.MeterProvider, propagation.TextMapPropagator, error) {
	return sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)),
		propagation.TraceContext{}, nil
}

func (p *probe) Shutdown(context.Context) error { return nil }

func (p *probe) collect(t *testing.T) []metricdata.Metrics {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

	var metrics []metricdata.Metrics
	for _, scope := range collected.ScopeMetrics {
		metrics = append(metrics, scope.Metrics...)
	}

	return metrics
}

// series is one series of the request duration histogram.
type series struct {
	transport, instance, procedure, code string
}

// requests returns how many requests each series of the duration histogram
// counted, and the time they took together.
func (p *probe) requests(t *testing.T) (map[series]uint64, float64) {
	t.Helper()

	counts, sum := map[series]uint64{}, 0.0
	for _, m := range p.collect(t) {
		data, ok := m.Data.(metricdata.Histogram[float64])
		if m.Name != telemetry.MetricServerDuration || !ok {
			continue
		}
		testza.AssertEqual(t, "s", m.Unit)

		for _, dp := range data.DataPoints {
			testza.AssertEqual(t, 4, dp.Attributes.Len())

			var s series
			for _, kv := range dp.Attributes.ToSlice() {
				switch string(kv.Key) {
				case telemetry.AttrTransport:
					s.transport = kv.Value.AsString()
				case telemetry.AttrInstance:
					s.instance = kv.Value.AsString()
				case telemetry.AttrProcedure:
					s.procedure = kv.Value.AsString()
				case telemetry.AttrCode:
					s.code = kv.Value.AsString()
				}
			}
			counts[s] += dp.Count
			sum += dp.Sum
		}
	}

	return counts, sum
}

// active returns how many requests the gauge says are being served.
func (p *probe) active(t *testing.T) int64 {
	t.Helper()

	var total int64
	for _, m := range p.collect(t) {
		if data, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == telemetry.MetricServerActive {
			for _, dp := range data.DataPoints {
				total += dp.Value
			}
		}
	}

	return total
}

// span returns the one ended span with the given name.
//
//nolint:ireturn // what the recorder holds
func (p *probe) span(t *testing.T, name string) sdktrace.ReadOnlySpan {
	t.Helper()

	var found []sdktrace.ReadOnlySpan
	for _, span := range p.spans.Ended() {
		if span.Name() == name {
			found = append(found, span)
		}
	}
	testza.AssertLen(t, found, 1, name)

	return found[0]
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

// exceptions returns the messages of the errors recorded on span.
func exceptions(span sdktrace.ReadOnlySpan) []string {
	var messages []string
	for _, event := range span.Events() {
		if event.Name != exceptionName {
			continue
		}
		for _, kv := range event.Attributes {
			if kv.Key == "exception.message" {
				messages = append(messages, kv.Value.AsString())
			}
		}
	}

	return messages
}

// eventually waits for what happens once the response is on the wire.
func eventually(t *testing.T, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func shopRoutes(app *fiber.App) {
	app.Get("/users/:id", func(c fiber.Ctx) error { return c.JSON(fiber.Map{"id": c.Params("id")}) })
	app.Get("/orders/:id", func(fiber.Ctx) error { return apperrors.NotFound("no such order") })
	app.Get("/ledger/:id", func(fiber.Ctx) error { return apperrors.Internal(ledgerFailure).WithCause(errLedger) })
}

func denyOnHeader(c fiber.Ctx) error {
	if c.Get(denyHeader) != "" {
		return apperrors.Unauthenticated("authentication required")
	}

	return c.Next() //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
}

func TestTelemetry_MeasuresEachRequestUnderItsProcedureAndCode(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(fiberserver.WithName(publicInstance), routes(shopRoutes), fiberserver.WithSlot(fiberserver.SlotAuth, denyOnHeader))
	testkit.NewRuntimeHarness(t, p, m)

	send(t, m, userPath, nil)
	send(t, m, userPath, nil)
	send(t, m, "/orders/7", nil)
	send(t, m, "/ledger/7", nil)
	// Turned away before routing reached the route it was heading for.
	send(t, m, userPath, map[string]string{denyHeader: "1"})
	// No route: one name for every such path.
	send(t, m, "/no/such/route", nil)
	send(t, m, "/wp-login.php", nil)

	counts, _ := p.requests(t)
	want := map[series]uint64{}
	for procedure, byCode := range map[string]map[string]uint64{
		userProcedure:      {telemetry.CodeOK: 2, "UNAUTHENTICATED": 1},
		orderProcedure:     {codeNotFound: 1},
		ledgerProcedure:    {codeInternal: 1},
		unmatchedProcedure: {codeNotFound: 2},
	} {
		for code, count := range byCode {
			want[series{transport: transportFiber, instance: publicInstance, procedure: procedure, code: code}] = count
		}
	}
	testza.AssertEqual(t, want, counts)
	testza.AssertEqual(t, int64(0), p.active(t))

	testza.AssertLen(t, p.spans.Ended(), 7)
	for _, span := range p.spans.Ended() {
		testza.AssertEqual(t, span.Name(), spanAttrs(span)[telemetry.AttrProcedure])
	}
}

func TestTelemetry_SpanDescribesTheRequestAndContinuesTheCallersTrace(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(fiberserver.WithName(publicInstance), routes(shopRoutes))
	testkit.NewRuntimeHarness(t, p, m)

	send(t, m, userPath+"?token=hunter2", map[string]string{"Traceparent": traceparent, fiberserver.RequestIDHeader: validUUID})

	span := p.span(t, userProcedure)
	testza.AssertEqual(t, trace.SpanKindServer, span.SpanKind())
	testza.AssertEqual(t, codes.Unset, span.Status().Code)
	testza.AssertEqual(t, inboundTraceID, span.SpanContext().TraceID().String())
	testza.AssertEqual(t, inboundSpanID, span.Parent().SpanID().String())
	testza.AssertTrue(t, span.Parent().IsRemote())

	// Exactly these: nothing a caller chooses freely (query string, Host) and
	// nothing about who called.
	testza.AssertEqual(t, map[string]string{
		telemetry.AttrTransport:     transportFiber,
		telemetry.AttrInstance:      publicInstance,
		telemetry.AttrProcedure:     userProcedure,
		telemetry.AttrCode:          telemetry.CodeOK,
		lakta.RequestIDAttribute:    validUUID,
		"http.request.method":       http.MethodGet,
		"http.route":                "/users/:id",
		"url.path":                  userPath,
		"url.scheme":                "http",
		"http.response.status_code": "200",
	}, spanAttrs(span))
}

func TestTelemetry_OnlyAFaultOfTheServiceFailsTheSpan(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(routes(shopRoutes))
	testkit.NewRuntimeHarness(t, p, m)

	send(t, m, "/orders/7", nil)
	_, _, body := send(t, m, "/ledger/7", nil)

	mistake := p.span(t, orderProcedure)
	testza.AssertEqual(t, codes.Unset, mistake.Status().Code)
	testza.AssertEqual(t, "404", spanAttrs(mistake)["http.response.status_code"])
	testza.AssertLen(t, exceptions(mistake), 0)

	// The response is opaque; the span says what went wrong.
	testza.AssertNotContains(t, body, ledgerFailure)
	testza.AssertNotContains(t, body, errLedger.Error())

	fault := p.span(t, ledgerProcedure)
	testza.AssertEqual(t, codes.Error, fault.Status().Code)
	testza.AssertEqual(t, codeInternal, fault.Status().Description)
	testza.AssertEqual(t, codeInternal, spanAttrs(fault)[telemetry.AttrCode])
	testza.AssertEqual(t, "500", spanAttrs(fault)["http.response.status_code"])
	testza.AssertEqual(t, []string{errLedger.Error()}, exceptions(fault))
}

func TestTelemetry_LeavesOutTheModulesOwnHealthRoute(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(
		func(c *fiberserver.Config) { c.HealthPath = healthPath },
		routes(func(app *fiber.App) {
			okRoute(app)
			// The application's own probe is a route like any other.
			app.Get("/livez", noContent)
		}),
	)
	testkit.NewRuntimeHarness(t, p, healthModule(), m)

	testza.AssertEqual(t, http.StatusOK, call(t, m, http.MethodGet, healthPath, "").status)
	testza.AssertEqual(t, http.StatusOK, call(t, m, http.MethodHead, healthPath, "").status)
	call(t, m, http.MethodGet, "/", "")
	call(t, m, http.MethodGet, "/livez", "")

	counts, _ := p.requests(t)
	testza.AssertEqual(t, map[series]uint64{
		{transport: transportFiber, instance: lakta.DefaultInstance, procedure: "GET /", code: telemetry.CodeOK}:      1,
		{transport: transportFiber, instance: lakta.DefaultInstance, procedure: "GET /livez", code: telemetry.CodeOK}: 1,
	}, counts)
	testza.AssertLen(t, p.spans.Ended(), 2)
}

// However a request ends, it is measured once and its span is ended once.
func TestTelemetry_EndsEveryRequestOnce(t *testing.T) {
	t.Parallel()

	failing := failingRoute(errForeign)
	teapot := func(c fiber.Ctx, _ error) error { return c.SendStatus(http.StatusTeapot) }

	tests := map[string]struct {
		options []fiberserver.Option
		path    string
		status  int
		code    string
		failed  bool
	}{
		"a failure the boundary renders": {
			options: []fiberserver.Option{failing},
			status:  http.StatusInternalServerError, code: codeInternal, failed: true,
		},
		"a panic the recovery slot catches": {
			options: []fiberserver.Option{routes(func(app *fiber.App) { app.Get("/", func(fiber.Ctx) error { panic("boom") }) })},
			status:  http.StatusInternalServerError, code: codeInternal, failed: true,
		},
		"a panic only the module's guard catches": {
			options: []fiberserver.Option{
				fiberserver.ReplaceSlot(fiberserver.SlotRecovery),
				routes(func(app *fiber.App) { app.Get("/", func(fiber.Ctx) error { panic("boom") }) }),
			},
			status: http.StatusInternalServerError, code: codeInternal, failed: true,
		},
		"an answer an inner slot wrote itself": {
			options: []fiberserver.Option{
				routes(okRoute),
				fiberserver.WithSlot(fiberserver.SlotLimits, func(c fiber.Ctx) error { return c.SendStatus(http.StatusTooManyRequests) }),
			},
			status: http.StatusTooManyRequests, code: "RESOURCE_EXHAUSTED",
		},
		"an error handler of the application": {
			options: []fiberserver.Option{failing, fiberserver.WithErrorHandler(teapot)},
			status:  http.StatusTeapot, code: codeInvalidArgument,
		},
		"an error handler that says what it answered": {
			options: []fiberserver.Option{failing, fiberserver.WithErrorHandler(func(c fiber.Ctx, err error) error {
				lakta.ReportOutcome(c.Context(), "UNAVAILABLE", err)
				return c.SendStatus(http.StatusBadGateway)
			})},
			status: http.StatusBadGateway, code: "UNAVAILABLE", failed: true,
		},
		"fiber's own error handler": {
			options: []fiberserver.Option{failingRoute(fiber.NewError(http.StatusNotFound, "gone")), fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary)},
			status:  http.StatusNotFound, code: codeNotFound,
		},
		// fiber hands such an error to the mounted app's handler, not the module's.
		"the error handler of a mounted app": {
			options: []fiberserver.Option{routes(func(app *fiber.App) {
				admin := fiber.New(fiber.Config{ErrorHandler: teapot})
				admin.Get("/fail", func(fiber.Ctx) error { return errForeign })
				app.Use("/admin", admin)
			})},
			path: "/admin/fail", status: http.StatusTeapot, code: codeInvalidArgument,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newProbe()
			m := newServer(tt.options...)
			testkit.NewRuntimeHarness(t, p, m)

			path := tt.path
			if path == "" {
				path = "/"
			}
			procedure := http.MethodGet + " " + path

			// Twice: the second request must not find anything left of the first.
			for range 2 {
				testza.AssertEqual(t, tt.status, call(t, m, http.MethodGet, path, "").status)
			}

			eventually(t, func() bool { return len(p.spans.Ended()) == 2 })
			time.Sleep(20 * time.Millisecond) // anything ended twice would show up by now

			counts, _ := p.requests(t)
			testza.AssertEqual(t, map[series]uint64{
				{transport: transportFiber, instance: lakta.DefaultInstance, procedure: procedure, code: tt.code}: 2,
			}, counts)
			testza.AssertEqual(t, int64(0), p.active(t))

			spans := p.spans.Ended()
			testza.AssertLen(t, spans, 2)
			for _, span := range spans {
				testza.AssertEqual(t, procedure, span.Name())
				testza.AssertEqual(t, tt.failed, span.Status().Code == codes.Error)
			}
		})
	}
}

func TestTelemetry_AStreamedResponseIsMeasuredToItsEnd(t *testing.T) {
	t.Parallel()

	const streaming = 100 * time.Millisecond

	p := newProbe()
	m := newServer(routes(func(app *fiber.App) {
		app.Get("/events", func(c fiber.Ctx) error {
			return c.SendStreamWriter(func(w *bufio.Writer) {
				_, _ = w.WriteString("first\n")
				_ = w.Flush()
				time.Sleep(streaming)
				_, _ = w.WriteString("last\n")
			})
		})
	}))
	testkit.NewRuntimeHarness(t, p, m)

	testza.AssertEqual(t, "first\nlast\n", call(t, m, http.MethodGet, "/events", "").body)

	eventually(t, func() bool { return len(p.spans.Ended()) == 1 })

	counts, sum := p.requests(t)
	testza.AssertEqual(t, map[series]uint64{
		{transport: transportFiber, instance: lakta.DefaultInstance, procedure: "GET /events", code: telemetry.CodeOK}: 1,
	}, counts)
	testza.AssertTrue(t, sum >= streaming.Seconds(), "measured %vs of a stream that took %v", sum, streaming)
	testza.AssertEqual(t, int64(0), p.active(t))
}

// The error handler runs once the error has left the pipeline, and still
// belongs to the request: what it logs carries the trace and the request ID.
func TestTelemetry_ErrorHandlerRunsInTheRequestsSpan(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(failingRoute(errForeign), fiberserver.WithErrorHandler(func(c fiber.Ctx, _ error) error {
		return c.Status(http.StatusTeapot).SendString(trace.SpanContextFromContext(c.Context()).TraceID().String() + " " + lakta.RequestID(c.Context()))
	}))
	testkit.NewRuntimeHarness(t, p, m)

	_, _, body := send(t, m, "/", map[string]string{"Traceparent": traceparent, fiberserver.RequestIDHeader: validUUID})
	testza.AssertEqual(t, inboundTraceID+" "+validUUID, body)
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	p := newProbe()
	m := newServer(routes(shopRoutes), fiberserver.ReplaceSlot(fiberserver.SlotTelemetry))
	testkit.NewRuntimeHarness(t, p, m)

	send(t, m, userPath, nil)
	send(t, m, "/ledger/7", nil)

	testza.AssertLen(t, p.spans.Ended(), 0)
	testza.AssertLen(t, p.collect(t), 0)
}
