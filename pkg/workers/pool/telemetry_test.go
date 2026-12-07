package pool_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/lakta/pkg/workers/pool"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const (
	internal    = string(apperrors.CodeInternal)
	unavailable = string(apperrors.CodeUnavailable)
)

// probe is the providers an otel module would put in DI, keeping what the
// pool module emits to them.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer trace.Tracer
}

// probedPool returns the one pool of a module instance named io that reports
// to the probe.
func probedPool(t *testing.T, options ...pool.Option) (*probe, *pool.Pool) {
	t.Helper()

	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.tracer = provider.Tracer("test")

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, provider)
	testkit.WithValue[metric.MeterProvider](h, sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)))

	m := pool.NewModule(append(options, pool.WithName(ioInstance), pool.WithPool(emails, pool.PoolConfig{Workers: 1}))...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	reg, err := lakta.Invoke[*pool.Registry](h.Ctx())
	testza.AssertNoError(t, err)
	workers, err := reg.Get(emails)
	testza.AssertNoError(t, err)

	return p, workers
}

// taskRuns returns how many runs lakta.task.duration counted per lakta.code,
// after checking the attributes every series carries.
func (p *probe) taskRuns(t *testing.T, want map[string]string) map[string]uint64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNoError(t, p.reader.Collect(context.Background(), &collected))

	runs := map[string]uint64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != telemetry.MetricTaskDuration {
				continue
			}

			testza.AssertEqual(t, "s", m.Unit)
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints { //nolint:forcetypeassert // the instrument is a histogram
				attrs := map[string]string{}
				for _, kv := range dp.Attributes.ToSlice() {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}

				runs[attrs[telemetry.AttrCode]] = dp.Count
				delete(attrs, telemetry.AttrCode)
				testza.AssertEqual(t, want, attrs)
				testza.AssertEqual(t, 0.005, dp.Bounds[0])
			}
		}
	}

	return runs
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsString()
	}

	return attrs
}

func TestTelemetry_EveryTaskIsMeasuredAndTraced(t *testing.T) {
	t.Parallel()

	p, workers := probedPool(t)

	testza.AssertNoError(t, workers.Submit(t.Context(), succeed))
	testza.AssertNoError(t, workers.Submit(t.Context(), fail))
	testza.AssertNoError(t, workers.Submit(t.Context(), func(context.Context) error { return apperrors.Unavailable("smtp is down") }))
	drain(t.Context(), t, workers, func(context.Context) error { panic("kaboom") })

	identity := map[string]string{telemetry.AttrTaskKind: lakta.TaskPool, telemetry.AttrProcedure: emails, telemetry.AttrInstance: ioInstance}
	testza.AssertEqual(t, map[string]uint64{telemetry.CodeOK: 1, internal: 2, unavailable: 1}, p.taskRuns(t, identity))

	spans := p.spans.Ended()
	testza.AssertEqual(t, 4, len(spans))

	for i, code := range []string{telemetry.CodeOK, internal, unavailable, internal} {
		testza.AssertEqual(t, "pool "+emails, spans[i].Name())
		testza.AssertEqual(t, trace.SpanKindInternal, spans[i].SpanKind())

		attrs := spanAttrs(spans[i])
		testza.AssertEqual(t, code, attrs[telemetry.AttrCode])
		testza.AssertNotEqual(t, "", attrs[lakta.RequestIDAttribute])
		delete(attrs, telemetry.AttrCode)
		delete(attrs, lakta.RequestIDAttribute)
		testza.AssertEqual(t, identity, attrs)

		// A task has no caller to blame: every failure is the service's.
		if code == telemetry.CodeOK {
			testza.AssertEqual(t, codes.Unset, spans[i].Status().Code)
		} else {
			testza.AssertEqual(t, codes.Error, spans[i].Status().Code)
		}
	}
}

func TestTelemetry_TaskContinuesTheTraceOfAFinishedRequest(t *testing.T) {
	t.Parallel()

	p, workers := probedPool(t)

	ctx, request := p.tracer.Start(t.Context(), "GET /orders/:id")
	release := make(chan struct{})

	var inTask trace.Span
	testza.AssertNoError(t, workers.Submit(ctx, func(ctx context.Context) error {
		<-release
		inTask = trace.SpanFromContext(ctx)
		// What puts trace IDs on the task's log lines: a span that is still recording.
		testza.AssertTrue(t, inTask.IsRecording())

		return nil
	}))

	// The handler has answered before the task runs.
	request.End()
	close(release)
	testza.AssertNoError(t, workers.Close(t.Context()))

	spans := p.spans.Ended()
	testza.AssertEqual(t, 2, len(spans))

	task := spans[1]
	testza.AssertEqual(t, "pool "+emails, task.Name())
	testza.AssertEqual(t, request.SpanContext().TraceID(), task.SpanContext().TraceID())
	testza.AssertEqual(t, request.SpanContext().SpanID(), task.Parent().SpanID())
	testza.AssertEqual(t, task.SpanContext().SpanID(), inTask.SpanContext().SpanID())
}

func TestTelemetry_EmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	p, workers := probedPool(t, pool.ReplaceSlot(lakta.SlotTelemetry))

	testza.AssertNoError(t, workers.Submit(t.Context(), fail))
	drain(t.Context(), t, workers, succeed)

	testza.AssertEqual(t, 0, len(p.spans.Ended()))
	testza.AssertEqual(t, 0, len(p.taskRuns(t, nil)))
}
