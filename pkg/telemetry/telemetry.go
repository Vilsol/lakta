// Package telemetry is the tracing and metrics every lakta server, client and
// task runner emits, so that one dashboard and one set of alerts fit a
// service whatever it speaks.
//
// Three duration histograms, in seconds, and one gauge:
//
//	lakta.server.request.duration   a request served
//	lakta.server.active_requests    requests being served
//	lakta.client.request.duration   a call made, retries included
//	lakta.task.duration             a background task run
//
// each with the attributes lakta.procedure, lakta.code and lakta.instance,
// and lakta.transport (servers and clients) or lakta.task.kind (tasks). A
// span accompanies each, named after the procedure and carrying the same
// attributes next to whatever standard ones its transport adds.
//
// lakta.code is "OK" or the canonical error code, the same on every
// transport. lakta.procedure must be bounded: a route pattern, an RPC method,
// a job name, never a raw path.
package telemetry

import (
	"context"
	"errors"
	"sync"
	"time"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Attribute keys shared by every metric and span.
const (
	AttrTransport = "lakta.transport"
	AttrProcedure = "lakta.procedure"
	AttrCode      = "lakta.code"
	AttrInstance  = lakta.InstanceAttribute
	AttrTaskKind  = "lakta.task.kind"

	// CodeOK is the lakta.code of a request, call or task that succeeded.
	CodeOK = "OK"
)

// Metric names.
const (
	MetricServerDuration = "lakta.server.request.duration"
	MetricServerActive   = "lakta.server.active_requests"
	MetricClientDuration = "lakta.client.request.duration"
	MetricTaskDuration   = "lakta.task.duration"
)

const scope = "github.com/Vilsol/lakta/pkg/telemetry"

// durationBuckets are the boundaries, in seconds, OpenTelemetry recommends
// for request durations. The SDK default boundaries suit milliseconds and
// would put every request under five seconds into one bucket.
//
//nolint:gochecknoglobals // the recommended boundaries, read only
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

// Providers is where a module's telemetry goes.
type Providers struct {
	Tracer     trace.TracerProvider
	Meter      metric.MeterProvider
	Propagator propagation.TextMapPropagator
}

// ProvidersFrom takes each provider from DI when a module provides it (the
// otel module does) and from the process-wide one otherwise, the same way for
// every module: a service then never reports half its telemetry to one place
// and half to another.
func ProvidersFrom(
	tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) Providers {
	p := Providers{Tracer: otel.GetTracerProvider(), Meter: otel.GetMeterProvider(), Propagator: otel.GetTextMapPropagator()}
	if v, ok := tp.Get(); ok {
		p.Tracer = v
	}
	if v, ok := mp.Get(); ok {
		p.Meter = v
	}
	if v, ok := propagator.Get(); ok {
		p.Propagator = v
	}

	return p
}

// Server instruments the requests one server module instance serves.
type Server struct{ side }

// Client instruments the calls one client module instance makes.
type Client struct{ side }

// side is what Server and Client share.
type side struct {
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   metric.Float64Histogram
	active     metric.Int64UpDownCounter // nil on the client side
	kind       trace.SpanKind
	startOpts  []trace.SpanStartOption // built once: an option is an allocation per request otherwise
	transport  attribute.KeyValue
	instance   attribute.KeyValue
	options    sync.Map // optionKey -> *measurement
}

// measurement is the attribute set of one series, in the shapes the
// instruments take. Both are slices so that passing them is not a variadic
// allocation per request.
type measurement struct {
	record []metric.RecordOption
	add    []metric.AddOption
}

// optionKey identifies the attribute set of one measurement. The sets are few
// (procedures times codes), so each is built once and reused: the labels of
// a request then cost no allocation.
type optionKey struct{ procedure, code string }

// NewServer returns the instrumentation of a server module instance.
// transport is how it is reached ("fiber", "grpc", "connect").
func NewServer(p Providers, transport, instance string) (*Server, error) {
	s := &Server{side: newSide(p, trace.SpanKindServer, transport, instance)}
	meter := p.Meter.Meter(scope)

	var err error
	if s.duration, err = durationHistogram(meter, MetricServerDuration, "Duration of the requests a server served."); err != nil {
		return nil, err
	}

	s.active, err = meter.Int64UpDownCounter(MetricServerActive,
		metric.WithUnit("{request}"), metric.WithDescription("Requests a server is serving right now."))
	if err != nil {
		return nil, err //nolint:wrapcheck // names the instrument
	}

	return s, nil
}

// NewClient returns the instrumentation of a client module instance.
// transport is how it calls ("grpc", "connect", "http").
func NewClient(p Providers, transport, instance string) (*Client, error) {
	c := &Client{side: newSide(p, trace.SpanKindClient, transport, instance)}

	var err error
	if c.duration, err = durationHistogram(p.Meter.Meter(scope), MetricClientDuration, "Duration of the calls a client made, retries included."); err != nil {
		return nil, err
	}

	return c, nil
}

func newSide(p Providers, kind trace.SpanKind, transport, instance string) side {
	return side{
		tracer:     p.Tracer.Tracer(scope),
		propagator: p.Propagator,
		kind:       kind,
		startOpts:  []trace.SpanStartOption{trace.WithSpanKind(kind)},
		transport:  attribute.String(AttrTransport, transport),
		instance:   attribute.String(AttrInstance, instance),
	}
}

//nolint:ireturn // an instrument is an interface
func durationHistogram(meter metric.Meter, name, description string) (metric.Float64Histogram, error) {
	return meter.Float64Histogram(name, //nolint:wrapcheck // names the instrument
		metric.WithUnit("s"), metric.WithDescription(description), metric.WithExplicitBucketBoundaries(durationBuckets...))
}

// Call is one request being served or one call being made.
type Call struct {
	ctx       context.Context //nolint:containedctx // the span's context, so a measurement can point at its trace
	side      *side
	span      trace.Span
	outcome   *lakta.Outcome
	procedure string
	start     time.Time
}

// Start begins a request. It continues the trace the caller sent in carrier,
// starts a span named name carrying attrs (the transport's standard
// attributes), and counts the request as active. procedure is the bounded
// name the request is measured under. The returned context carries the span
// and a lakta.Outcome for the error boundary to report to; End must be called
// once the request is answered.
func (s *Server) Start(
	ctx context.Context, procedure, name string, carrier propagation.TextMapCarrier, attrs ...attribute.KeyValue,
) (context.Context, *Call) {
	if carrier != nil {
		ctx = s.propagator.Extract(ctx, carrier)
	}

	ctx, call := s.start(ctx, procedure, name, attrs)
	s.active.Add(ctx, 1, s.option(procedure, "").add...)

	return ctx, call
}

// Start begins an outbound call. It starts a span named name carrying attrs
// and writes the trace context into carrier for the callee to continue.
// End must be called once the call has returned.
func (c *Client) Start(
	ctx context.Context, procedure, name string, carrier propagation.TextMapCarrier, attrs ...attribute.KeyValue,
) (context.Context, *Call) {
	ctx, call := c.start(ctx, procedure, name, attrs)
	if carrier != nil {
		c.propagator.Inject(ctx, carrier)
	}

	return ctx, call
}

func (s *side) start(ctx context.Context, procedure, name string, attrs []attribute.KeyValue) (context.Context, *Call) {
	start := time.Now()

	ctx, span := s.tracer.Start(ctx, name, s.startOpts...)
	if span.IsRecording() {
		span.SetAttributes(s.transport, s.instance, attribute.String(AttrProcedure, procedure))
		span.SetAttributes(attrs...)

		// A server's request ID slot runs further in and adds it there; an
		// outbound call is made under a request that already has one.
		if id := lakta.RequestID(ctx); id != "" {
			span.SetAttributes(attribute.String(lakta.RequestIDAttribute, id))
		}
	}

	ctx, outcome := lakta.WithOutcome(ctx)

	return ctx, &Call{ctx: ctx, side: s, span: span, outcome: outcome, procedure: procedure, start: start}
}

// End finishes the request or call. What the error boundary reported with
// lakta.ReportOutcome says what the caller was told and why; when nothing
// reported, code and err say it (code is empty for a success). attrs are
// added to the span: what is only known at the end, such as a status code.
//
// A server span is marked failed only for a fault of the service, a client
// span for any call that did not succeed.
func (c *Call) End(code apperrors.Code, err error, attrs ...attribute.KeyValue) {
	if c.outcome.Code != "" {
		code, err = apperrors.Code(c.outcome.Code), c.outcome.Err
	}

	label := CodeOK
	if code != "" {
		label = string(code)
	}

	now := time.Now()

	c.side.duration.Record(c.ctx, now.Sub(c.start).Seconds(), c.side.option(c.procedure, label).record...)
	if c.side.active != nil {
		c.side.active.Add(c.ctx, -1, c.side.option(c.procedure, "").add...)
	}

	if c.span.IsRecording() {
		c.span.SetAttributes(attribute.String(AttrCode, label))
		c.span.SetAttributes(attrs...)

		if failed := code != "" && (c.side.kind == trace.SpanKindClient || code.ServerFault()); failed {
			c.span.SetStatus(codes.Error, label)
			if err != nil {
				c.span.RecordError(recordable(err))
			}
		}
	}

	c.span.End()
}

// option returns the attribute set for procedure and code; an empty code is
// the set of the active-requests gauge, which has no code.
func (s *side) option(procedure, code string) *measurement {
	key := optionKey{procedure: procedure, code: code}
	if cached, ok := s.options.Load(key); ok {
		return cached.(*measurement) //nolint:forcetypeassert // only this function stores
	}

	attrs := []attribute.KeyValue{s.transport, s.instance, attribute.String(AttrProcedure, procedure)}
	if code != "" {
		attrs = append(attrs, attribute.String(AttrCode, code))
	}

	stored, _ := s.options.LoadOrStore(key, newMeasurement(attrs...))

	return stored.(*measurement) //nolint:forcetypeassert // only this function stores
}

func newMeasurement(attrs ...attribute.KeyValue) *measurement {
	option := metric.WithAttributeSet(attribute.NewSet(attrs...))
	return &measurement{record: []metric.RecordOption{option}, add: []metric.AddOption{option}}
}

// recordable is the error worth putting on a span: the cause behind an
// AppError, whose own text is only the message its caller was sent.
func recordable(err error) error {
	if appErr, ok := errors.AsType[*apperrors.AppError](err); ok {
		if cause := appErr.Unwrap(); cause != nil {
			return cause //nolint:wrapcheck // the cause is what is recorded
		}
	}

	return err
}
