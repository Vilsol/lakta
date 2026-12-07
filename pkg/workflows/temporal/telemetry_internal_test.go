package temporal

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
)

const (
	shipping  = "shipping"
	greetType = "greet"
)

// probe is the providers an otel module would put in DI, keeping what the
// temporal module emits to them.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer *sdktrace.TracerProvider
}

func newProbe(t *testing.T) (*probe, *testkit.Harness) {
	t.Helper()

	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, p.tracer)
	testkit.WithValue[metric.MeterProvider](h, sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)))

	return p, h
}

// activityRuns returns how many executions lakta.task.duration counted per
// activity and lakta.code, after checking the other attributes of each series.
func (p *probe) activityRuns(t *testing.T, instance string) map[[2]string]uint64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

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
				testza.AssertEqual(t, map[string]string{telemetry.AttrTaskKind: lakta.TaskActivity, telemetry.AttrInstance: instance}, attrs)
			}
		}
	}

	return runs
}

func TestActivityTelemetry_EveryExecutionIsMeasuredAndNotTracedAgain(t *testing.T) {
	t.Parallel()

	p, h := newProbe(t)
	env := activityEnv(t, h, initPipelineModule(t, h, WithName(shipping), WithRequiredSlots(lakta.SlotTelemetry)))
	env.RegisterActivity(greet)
	env.RegisterActivity(missingOrderActivity)
	env.RegisterActivity(failingActivity)

	_, err := env.ExecuteActivity(greet, guest)
	testza.AssertNil(t, err)
	_, err = env.ExecuteActivity(missingOrderActivity)
	testza.AssertNotNil(t, err)
	_, err = env.ExecuteActivity(failingActivity)
	testza.AssertNotNil(t, err)

	testza.AssertEqual(t, map[[2]string]uint64{
		{greetType, telemetry.CodeOK}:         1,
		{"missingOrderActivity", "NOT_FOUND"}: 1,
		{"failingActivity", "INTERNAL"}:       1,
	}, p.activityRuns(t, shipping))

	// The SDK's tracing interceptor traces the execution; the pipeline adds no span of its own.
	testza.AssertLen(t, p.spans.Started(), 0)
}

func TestActivityTelemetry_EmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	p, h := newProbe(t)
	env := activityEnv(t, h, initPipelineModule(t, h, ReplaceSlot(lakta.SlotTelemetry)))
	env.RegisterActivity(greet)

	_, err := env.ExecuteActivity(greet, guest)
	testza.AssertNil(t, err)

	testza.AssertLen(t, p.activityRuns(t, ""), 0)
}

func TestTracerOptions_SpansTheSDKStartsCarryTheInstance(t *testing.T) {
	t.Parallel()

	p, h := newProbe(t)
	m := NewModule(unreachable, WithName(shipping))

	var options opentelemetry.TracerOptions
	_, err := lakta.NewConstructor(func(tp lakta.Optional[trace.TracerProvider]) { options = m.tracerOptions(tp) }).Call(h.Ctx())
	testza.AssertNil(t, err)

	tracer, err := opentelemetry.NewTracer(options)
	testza.AssertNil(t, err)

	span, err := tracer.StartSpan(&interceptor.TracerStartSpanOptions{Operation: "RunActivity", Name: greetType})
	testza.AssertNil(t, err)
	span.Finish(&interceptor.TracerFinishSpanOptions{})

	ended := p.spans.Ended()
	testza.AssertLen(t, ended, 1)
	testza.AssertEqual(t, "RunActivity:"+greetType, ended[0].Name())

	var instance string
	for _, kv := range ended[0].Attributes() {
		if string(kv.Key) == lakta.InstanceAttribute {
			instance = kv.Value.AsString()
		}
	}
	testza.AssertEqual(t, shipping, instance)
}
