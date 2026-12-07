package telemetry

import (
	"context"
	"sync"
	"time"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// TaskOption adjusts Task.
type TaskOption func(*taskConfig)

type taskConfig struct{ span bool }

// WithoutSpan makes Task record the metric only, for a runtime that traces
// its tasks itself (a workflow engine's activities).
func WithoutSpan() TaskOption {
	return func(c *taskConfig) { c.span = false }
}

type taskKey struct{ kind, name, instance, code string }

// Task returns the telemetry of background tasks, for the telemetry slot of a
// module that runs them: lakta.task.duration for every run, and a span named
// after the task's kind and name. A task started by a request continues that
// request's trace.
func Task(p Providers, opts ...TaskOption) (lakta.TaskMiddleware, error) {
	cfg := taskConfig{span: true}
	for _, opt := range opts {
		opt(&cfg)
	}

	duration, err := durationHistogram(p.Meter.Meter(scope), MetricTaskDuration, "Duration of background task runs.")
	if err != nil {
		return nil, err
	}

	var (
		tracer    = p.Tracer.Tracer(scope)
		startOpts = []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindInternal)}
		options   sync.Map // taskKey -> *measurement
	)

	option := func(task lakta.Task, code string) *measurement {
		key := taskKey{kind: task.Kind, name: task.Name, instance: task.Instance, code: code}
		if cached, ok := options.Load(key); ok {
			return cached.(*measurement) //nolint:forcetypeassert // only this function stores
		}

		stored, _ := options.LoadOrStore(key, newMeasurement(
			attribute.String(AttrTaskKind, task.Kind), attribute.String(AttrProcedure, task.Name),
			attribute.String(AttrInstance, task.Instance), attribute.String(AttrCode, code),
		))

		return stored.(*measurement) //nolint:forcetypeassert // only this function stores
	}

	return func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
		start := time.Now()

		var span trace.Span
		if cfg.span {
			ctx, span = tracer.Start(ctx, taskSpanName(task), startOpts...)
		}

		err := next(ctx)

		code := CodeOK
		if err != nil {
			code = string(apperrors.CodeOf(err))
		}

		now := time.Now()
		duration.Record(ctx, now.Sub(start).Seconds(), option(task, code).record...)

		if span != nil {
			if span.IsRecording() {
				span.SetAttributes(
					attribute.String(AttrTaskKind, task.Kind), attribute.String(AttrProcedure, task.Name),
					attribute.String(AttrInstance, task.Instance), attribute.String(AttrCode, code),
				)
				// A task has no caller to blame: any failure is its own.
				if err != nil {
					span.SetStatus(codes.Error, code)
					span.RecordError(recordable(err))
				}
			}
			span.End()
		}

		return err
	}, nil
}

func taskSpanName(task lakta.Task) string {
	if task.Name == "" {
		return task.Kind
	}
	return task.Kind + " " + task.Name
}
