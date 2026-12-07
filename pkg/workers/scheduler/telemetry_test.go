package scheduler_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/Vilsol/lakta/pkg/workers/scheduler"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	noopmetric "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

// probe keeps what the scheduler module emits to the providers it holds.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer *sdktrace.TracerProvider
	meter  *sdkmetric.MeterProvider
}

func newProbe() *probe {
	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.meter = sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader))

	return p
}

// harness provides the probe through DI, the way the otel module does.
func (p *probe) harness(t *testing.T) *testkit.Harness {
	t.Helper()

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, p.tracer)
	testkit.WithValue[metric.MeterProvider](h, p.meter)

	return h
}

// taskRuns returns how many runs lakta.task.duration counted per job and
// lakta.code, after checking the other attributes every series carries.
func (p *probe) taskRuns(t *testing.T, instance string) map[[2]string]uint64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNoError(t, p.reader.Collect(context.Background(), &collected))

	runs := map[[2]string]uint64{}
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

				runs[[2]string{attrs[telemetry.AttrProcedure], attrs[telemetry.AttrCode]}] = dp.Count
				delete(attrs, telemetry.AttrProcedure)
				delete(attrs, telemetry.AttrCode)
				testza.AssertEqual(t, map[string]string{telemetry.AttrTaskKind: lakta.TaskJob, telemetry.AttrInstance: instance}, attrs)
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

func TestTelemetry_EveryRunIsMeasuredAndTraced(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		handler func(context.Context) error
		code    string
		status  codes.Code
	}{
		"ok":      {noop, telemetry.CodeOK, codes.Unset},
		"failure": {func(context.Context) error { return errBoom }, "INTERNAL", codes.Error},
		"coded":   {func(context.Context) error { return apperrors.Unavailable("warehouse is down") }, "UNAVAILABLE", codes.Error},
		"panic":   {func(context.Context) error { panic("kaboom") }, "INTERNAL", codes.Error},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newProbe()
			m := scheduler.NewModule(
				scheduler.WithName(reports),
				scheduler.WithRequiredSlots(lakta.SlotTelemetry),
				scheduler.WithJob(job, everyHour, tt.handler),
			)

			testza.AssertNoError(t, initScheduler(t, p.harness(t), m).RunNow(job))
			waitUntil(t, func() bool { return len(p.spans.Ended()) == 1 }, "span to end")

			span := p.spans.Ended()[0]
			testza.AssertEqual(t, "job "+job, span.Name())
			testza.AssertEqual(t, trace.SpanKindInternal, span.SpanKind())
			testza.AssertEqual(t, tt.status, span.Status().Code)
			// Nothing started the run, so it is the root of a trace of its own.
			testza.AssertFalse(t, span.Parent().IsValid())

			attrs := spanAttrs(span)
			testza.AssertNotEqual(t, "", attrs[lakta.RequestIDAttribute])
			delete(attrs, lakta.RequestIDAttribute)
			testza.AssertEqual(t, map[string]string{
				telemetry.AttrTaskKind: lakta.TaskJob, telemetry.AttrProcedure: job, telemetry.AttrInstance: reports, telemetry.AttrCode: tt.code,
			}, attrs)

			testza.AssertEqual(t, map[[2]string]uint64{{job, tt.code}: 1}, p.taskRuns(t, reports))
		})
	}
}

func TestTelemetry_EmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	p := newProbe()
	done := make(chan struct{}, 1)
	m := scheduler.NewModule(scheduler.ReplaceSlot(lakta.SlotTelemetry), scheduler.WithJob(job, everyHour, signal(done)))

	testza.AssertNoError(t, initScheduler(t, p.harness(t), m).RunNow(job))
	waitFor(t, done)
	testza.AssertNoError(t, m.Shutdown(t.Context()))

	testza.AssertEqual(t, 0, len(p.spans.Ended()))
	testza.AssertEqual(t, 0, len(p.taskRuns(t, "")))
}

// Without the otel module the slot is still filled and reports to the
// process-wide providers, like every other module.
//
//nolint:paralleltest // sets the process-wide providers
func TestTelemetry_FallsBackToTheGlobalProvidersWithoutAnOtelModule(t *testing.T) {
	const globalJob = "global-fallback"

	p := newProbe()
	otel.SetTracerProvider(p.tracer)
	otel.SetMeterProvider(p.meter)
	t.Cleanup(func() {
		otel.SetTracerProvider(nooptrace.NewTracerProvider())
		otel.SetMeterProvider(noopmetric.NewMeterProvider())
	})

	m := scheduler.NewModule(
		scheduler.WithName(reports),
		scheduler.WithRequiredSlots(lakta.SlotTelemetry),
		scheduler.WithJob(globalJob, everyHour, noop),
	)

	testza.AssertNoError(t, initScheduler(t, testkit.NewHarness(t), m).RunNow(globalJob))
	waitUntil(t, func() bool { return len(p.spans.Ended()) == 1 }, "span to end")

	testza.AssertEqual(t, "job "+globalJob, p.spans.Ended()[0].Name())
	testza.AssertEqual(t, map[[2]string]uint64{{globalJob, telemetry.CodeOK}: 1}, p.taskRuns(t, reports))
}
