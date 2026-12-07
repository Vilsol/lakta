package slog

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	traceIDKey = "trace_id"
	spanIDKey  = "span_id"

	// spanEventName is the name of the span event a log line is copied into.
	spanEventName = "log_record"
)

// traceHandler ties a log line to the trace it was written under: it adds the
// trace and span IDs, and copies the line into the span when events is set.
// It never changes the span's status: what the caller was answered decides
// that, not the level something was logged at.
type traceHandler struct {
	next   slog.Handler
	events bool
}

func (h traceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h traceHandler) Handle(ctx context.Context, record slog.Record) error {
	span := trace.SpanFromContext(ctx)

	// The span context, not IsRecording: an unsampled or already ended span
	// still names the trace the line belongs to.
	sc := span.SpanContext()
	if !sc.IsValid() {
		return h.next.Handle(ctx, record) //nolint:wrapcheck // a handler passes the next one's error on
	}

	if h.events && span.IsRecording() {
		span.AddEvent(spanEventName, trace.WithAttributes(eventAttrs(record)...))
	}

	record.AddAttrs(slog.String(traceIDKey, sc.TraceID().String()), slog.String(spanIDKey, sc.SpanID().String()))

	return h.next.Handle(ctx, record) //nolint:wrapcheck // a handler passes the next one's error on
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{next: h.next.WithAttrs(attrs), events: h.events}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{next: h.next.WithGroup(name), events: h.events}
}

// eventAttrs is a log line as span event attributes: its message, its level
// and the attributes of the call.
func eventAttrs(record slog.Record) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, record.NumAttrs()+2) //nolint:mnd // the message and the level
	attrs = append(attrs, attribute.String(slog.MessageKey, record.Message), attribute.String(slog.LevelKey, record.Level.String()))

	record.Attrs(func(attr slog.Attr) bool {
		attrs = appendEventAttr(attrs, "", attr)
		return true
	})

	return attrs
}

func appendEventAttr(attrs []attribute.KeyValue, prefix string, attr slog.Attr) []attribute.KeyValue {
	value := attr.Value.Resolve()
	if attr.Key == "" && value.Kind() != slog.KindGroup {
		return attrs
	}

	key := prefix + attr.Key

	switch value.Kind() {
	case slog.KindGroup:
		// A group without a key is inlined, as slog's own handlers do.
		if attr.Key != "" {
			prefix = key + "."
		}
		for _, member := range value.Group() {
			attrs = appendEventAttr(attrs, prefix, member)
		}

		return attrs
	case slog.KindBool:
		return append(attrs, attribute.Bool(key, value.Bool()))
	case slog.KindInt64:
		return append(attrs, attribute.Int64(key, value.Int64()))
	case slog.KindFloat64:
		return append(attrs, attribute.Float64(key, value.Float64()))
	case slog.KindString, slog.KindUint64, slog.KindDuration, slog.KindTime, slog.KindAny, slog.KindLogValuer:
		return append(attrs, attribute.String(key, value.String()))
	}

	return attrs
}
