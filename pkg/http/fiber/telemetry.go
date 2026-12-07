package fiberserver

import (
	"strings"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.36.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	telemetryTransport = "fiber"
	// unmatchedProcedure follows the method of a request no route serves: one
	// name for all of them, where the path would be a series per probed URL.
	unmatchedProcedure = " (unmatched)"

	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// openCallLocal keys the request's openCall in c.Locals.
type openCallLocal struct{}

// openCall is the telemetry of a request that has not been answered yet. It
// is ended by whoever learns the answer: the telemetry slot when the pipeline
// returns no error, the app's error handler (atBoundary) when it returns one,
// and fasthttp for what neither of them sees to its end.
type openCall struct {
	call     *telemetry.Call
	span     trace.Span
	response *fasthttp.Response
	// err is what the pipeline returned.
	err error
}

// end is safe to call again: only the first call ends the request.
func (o *openCall) end(err error) {
	if o.call == nil {
		return
	}

	status := o.response.StatusCode()
	if o.span.IsRecording() {
		o.span.SetAttributes(semconv.HTTPResponseStatusCode(status))
	}

	// The boundary reports the canonical code; the status stands in for it
	// when the answer was written by something else.
	o.call.End(apperrors.CodeFromHTTP(status), err)
	o.call = nil
}

// Close ends a request nothing else ended. fasthttp closes what is left in
// c.Locals once the response is written: that is when a streamed body ends,
// and the only place left when fiber gave the error to the error handler of a
// mounted app instead of the module's.
func (o *openCall) Close() error {
	o.end(o.err)
	return nil
}

// newTelemetry measures and traces each request with lakta's own
// instrumentation, under the procedure the request is heading for. It is
// resolved before the rest of the pipeline runs, so a request an inner slot
// turns away (401, 429) still counts against its route.
//
// Requests to the module's own health route are left out, as in the access
// log: probes would drown the requests worth measuring.
func newTelemetry(
	cfg *Config, tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (fiber.Handler, error) {
	server, err := telemetry.NewServer(telemetry.ProvidersFrom(tp, mp, propagator), telemetryTransport, cfg.Name)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to create the server instruments")
	}

	healthPath := cfg.HealthPath

	return func(c fiber.Ctx) error {
		method, route := c.Method(), routeOf(c)

		var procedure string
		switch {
		case route == nil:
			procedure = method + unmatchedProcedure
		case healthPath != "" && route.pattern == healthPath && (method == fiber.MethodGet || method == fiber.MethodHead):
			return c.Next()
		default:
			procedure = route.procedure
		}

		ctx, call := server.Start(c.Context(), procedure, procedure, requestHeaders{header: &c.Request().Header})
		c.SetContext(ctx)

		// Set here instead of handed to Start: an unsampled request then pays
		// for none of them.
		span := trace.SpanFromContext(ctx)
		if span.IsRecording() {
			span.SetAttributes(requestAttributes(c, method, route)...)
		}

		open := &openCall{call: call, span: span, response: c.Response()}
		// Not c.Locals: its variadic value is an allocation per request.
		c.RequestCtx().SetUserValue(openCallLocal{}, open)

		err := c.Next()
		if err != nil {
			// The status is the error handler's to choose, and it runs once
			// the error has left the pipeline: atBoundary ends the call then.
			open.err = err

			return err //nolint:wrapcheck // handler errors must reach fiber's error handler unchanged
		}

		// A streamed body is written after the handler returned and the
		// request lasts until it ends: Close measures that.
		if !c.Response().IsBodyStream() {
			open.end(nil)
		}

		return nil
	}, nil
}

// requestAttributes leaves out what a caller chooses freely or what may hold
// a secret: the query string, the Host header, the caller's address.
func requestAttributes(c fiber.Ctx, method string, route *procedureRoute) []attribute.KeyValue {
	scheme := schemeHTTP
	if c.Scheme() == schemeHTTPS {
		scheme = schemeHTTPS
	}

	const count = 4

	attrs := append(make([]attribute.KeyValue, 0, count),
		semconv.HTTPRequestMethodKey.String(method),
		// fiber reuses the path's memory for the next request; the span is exported later.
		semconv.URLPath(strings.Clone(c.Path())),
		semconv.URLScheme(scheme),
	)
	if route != nil {
		attrs = append(attrs, semconv.HTTPRoute(route.pattern))
	}

	return attrs
}

// endOpenCall ends the request's telemetry with the answer the error handler
// rendered; err is the error it rendered.
func endOpenCall(c fiber.Ctx, err error) {
	if open, ok := c.Locals(openCallLocal{}).(*openCall); ok {
		open.end(err)
	}
}

// requestHeaders hands the caller's trace context to the propagator without
// copying the headers into a map. A value is copied: fiber reuses the
// header's memory for the next request and a trace state outlives this one.
type requestHeaders struct{ header *fasthttp.RequestHeader }

func (h requestHeaders) Get(key string) string { return string(h.header.Peek(key)) }

func (h requestHeaders) Set(key, value string) { h.header.Set(key, value) }

func (h requestHeaders) Keys() []string {
	keys := make([]string, 0, h.header.Len())
	for key := range h.header.All() {
		keys = append(keys, string(key))
	}

	return keys
}
