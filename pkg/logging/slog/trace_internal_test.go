package slog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// traceProbe is a JSON logger and the spans its lines were written under.
type traceProbe struct {
	logger *slog.Logger
	out    *bytes.Buffer
	spans  *tracetest.SpanRecorder
	tracer trace.Tracer
}

func newTraceProbe(t *testing.T, sampler sdktrace.Sampler, options ...Option) *traceProbe {
	t.Helper()

	p := &traceProbe{out: &bytes.Buffer{}, spans: tracetest.NewSpanRecorder()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSpanProcessor(p.spans)).Tracer("test")

	m := NewModule(append([]Option{func(c *Config) { c.Format = FormatJSON }, WithWriter(p.out)}, options...)...)
	testza.AssertNil(t, lakta.InitModule(testkit.NewHarness(t).Ctx(), m))
	p.logger = m.logger

	return p
}

func (p *traceProbe) line(t *testing.T) map[string]any {
	t.Helper()

	var line map[string]any
	testza.AssertNil(t, json.Unmarshal(p.out.Bytes(), &line))

	return line
}

func withSpanEvents(c *Config) { c.SpanEvents = true }

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestTraceIDs_OnALineUnderAnUnsampledSpan(t *testing.T) {
	p := newTraceProbe(t, sdktrace.NeverSample())

	ctx, span := p.tracer.Start(t.Context(), "op")
	defer span.End()

	testza.AssertFalse(t, span.IsRecording())

	p.logger.InfoContext(ctx, "hello")

	line := p.line(t)
	testza.AssertEqual(t, span.SpanContext().TraceID().String(), line[traceIDKey])
	testza.AssertEqual(t, span.SpanContext().SpanID().String(), line[spanIDKey])
}

// A worker pool task or an event handler logs after the request that started
// it has been answered.
//
//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestTraceIDs_OnALineAfterTheSpanEnded(t *testing.T) {
	p := newTraceProbe(t, sdktrace.AlwaysSample())

	ctx, span := p.tracer.Start(t.Context(), "op")
	span.End()

	p.logger.InfoContext(ctx, "late")

	line := p.line(t)
	testza.AssertEqual(t, span.SpanContext().TraceID().String(), line[traceIDKey])
	testza.AssertEqual(t, span.SpanContext().SpanID().String(), line[spanIDKey])
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestTraceIDs_AbsentWithoutASpan(t *testing.T) {
	p := newTraceProbe(t, sdktrace.AlwaysSample())

	p.logger.InfoContext(t.Context(), "hello")

	line := p.line(t)
	_, hasTraceID := line[traceIDKey]
	_, hasSpanID := line[spanIDKey]
	testza.AssertFalse(t, hasTraceID)
	testza.AssertFalse(t, hasSpanID)
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestErrorLine_LeavesTheSpanAlone(t *testing.T) {
	for name, options := range map[string][]Option{"default": nil, "span events": {withSpanEvents}} {
		t.Run(name, func(t *testing.T) {
			p := newTraceProbe(t, sdktrace.AlwaysSample(), options...)

			ctx, span := p.tracer.Start(t.Context(), "op")
			p.logger.ErrorContext(ctx, "query failed")
			span.End()

			ended := p.spans.Ended()
			testza.AssertLen(t, ended, 1)
			testza.AssertEqual(t, codes.Unset, ended[0].Status().Code)
			testza.AssertEqual(t, "", ended[0].Status().Description)
		})
	}
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSpanEvents_OffByDefault(t *testing.T) {
	p := newTraceProbe(t, sdktrace.AlwaysSample())

	ctx, span := p.tracer.Start(t.Context(), "op")
	p.logger.InfoContext(ctx, "hello")
	span.End()

	testza.AssertLen(t, p.spans.Ended()[0].Events(), 0)
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSpanEvents_CopyTheLineIntoTheSpan(t *testing.T) {
	p := newTraceProbe(t, sdktrace.AlwaysSample(), withSpanEvents)

	ctx, span := p.tracer.Start(t.Context(), "op")
	p.logger.WarnContext(ctx, "retrying", slog.Int("attempt", 2), slog.Group("peer", slog.String("name", "data")), slog.Bool("last", false))
	span.End()

	events := p.spans.Ended()[0].Events()
	testza.AssertLen(t, events, 1)
	testza.AssertEqual(t, spanEventName, events[0].Name)

	got := map[string]any{}
	for _, kv := range events[0].Attributes {
		got[string(kv.Key)] = kv.Value.AsInterface()
	}

	testza.AssertEqual(t, map[string]any{
		"msg": "retrying", "level": "WARN", "attempt": int64(2), "peer.name": "data", "last": false,
	}, got)

	// The line itself is written as before.
	testza.AssertEqual(t, "retrying", p.line(t)["message"])
}

// The event is for the span's own exporter: under a span that records nothing
// there is nowhere to put it, and the line must still be written.
//
//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSpanEvents_SkippedWhenTheSpanDoesNotRecord(t *testing.T) {
	p := newTraceProbe(t, sdktrace.NeverSample(), withSpanEvents)

	ctx, span := p.tracer.Start(t.Context(), "op")
	p.logger.InfoContext(ctx, "hello")
	span.End()

	testza.AssertLen(t, p.spans.Ended(), 0)
	testza.AssertEqual(t, span.SpanContext().TraceID().String(), p.line(t)[traceIDKey])
}
