package bus_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/events/bus"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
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

// probe is the providers an otel module would put in DI, keeping what the bus
// module emits to them.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer trace.Tracer
}

// probedBus returns the bus of a module instance named orders that reports to
// the probe.
func probedBus(t *testing.T, options ...bus.Option) (*probe, *bus.Bus) {
	t.Helper()

	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.tracer = provider.Tracer("test")

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, provider)
	testkit.WithValue[metric.MeterProvider](h, sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)))

	m := bus.NewModule(append(options, bus.WithName(orders))...)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	events, err := lakta.Invoke[*bus.Bus](h.Ctx())
	testza.AssertNoError(t, err)

	return p, events
}

// taskRuns returns how many deliveries lakta.task.duration counted per
// lakta.code, after checking the attributes every series carries.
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

// failByID succeeds on event 0, fails on 1, fails with a code on 2 and panics on 3.
func failByID(_ context.Context, e userCreated) error {
	switch e.ID {
	case 1:
		return errBoom
	case 2:
		return apperrors.Unavailable("mail server is down")
	case 3:
		panic("kaboom")
	default:
		return nil
	}
}

func TestTelemetry_EveryAsyncDeliveryIsMeasuredAndTraced(t *testing.T) {
	t.Parallel()

	p, events := probedBus(t)

	deliver(t.Context(), t, events, failByID, userCreated{ID: 0}, userCreated{ID: 1}, userCreated{ID: 2}, userCreated{ID: 3})

	identity := map[string]string{telemetry.AttrTaskKind: lakta.TaskEvent, telemetry.AttrProcedure: eventName, telemetry.AttrInstance: orders}
	testza.AssertEqual(t, map[string]uint64{telemetry.CodeOK: 1, internal: 2, unavailable: 1}, p.taskRuns(t, identity))

	spans := p.spans.Ended()
	testza.AssertEqual(t, 4, len(spans))

	for i, code := range []string{telemetry.CodeOK, internal, unavailable, internal} {
		testza.AssertEqual(t, "event "+eventName, spans[i].Name())
		testza.AssertEqual(t, trace.SpanKindInternal, spans[i].SpanKind())

		attrs := spanAttrs(spans[i])
		testza.AssertEqual(t, code, attrs[telemetry.AttrCode])
		testza.AssertNotEqual(t, "", attrs[lakta.RequestIDAttribute])
		delete(attrs, telemetry.AttrCode)
		delete(attrs, lakta.RequestIDAttribute)
		testza.AssertEqual(t, identity, attrs)

		// A delivery has no caller to blame: every failure is the service's.
		if code == telemetry.CodeOK {
			testza.AssertEqual(t, codes.Unset, spans[i].Status().Code)
		} else {
			testza.AssertEqual(t, codes.Error, spans[i].Status().Code)
		}
	}
}

func TestTelemetry_DeliveryContinuesTheTraceOfAFinishedRequest(t *testing.T) {
	t.Parallel()

	p, events := probedBus(t)

	ctx, request := p.tracer.Start(t.Context(), "POST /users")
	release := make(chan struct{})

	var inHandler trace.Span
	bus.SubscribeAsync(events, func(ctx context.Context, _ userCreated) error {
		<-release
		inHandler = trace.SpanFromContext(ctx)
		// What puts trace IDs on the handler's log lines: a span that is still recording.
		testza.AssertTrue(t, inHandler.IsRecording())

		return nil
	})
	testza.AssertNoError(t, bus.Publish(ctx, events, userCreated{ID: 1}))

	// The handler of the request has answered before the event is delivered.
	request.End()
	close(release)
	testza.AssertNoError(t, events.Close(t.Context()))

	spans := p.spans.Ended()
	testza.AssertEqual(t, 2, len(spans))

	delivery := spans[1]
	testza.AssertEqual(t, "event "+eventName, delivery.Name())
	testza.AssertEqual(t, request.SpanContext().TraceID(), delivery.SpanContext().TraceID())
	testza.AssertEqual(t, request.SpanContext().SpanID(), delivery.Parent().SpanID())
	testza.AssertEqual(t, delivery.SpanContext().SpanID(), inHandler.SpanContext().SpanID())
}

func TestTelemetry_SyncDeliveryIsPartOfThePublisher(t *testing.T) {
	t.Parallel()

	p, events := probedBus(t)
	bus.Subscribe(events, succeed)

	testza.AssertNoError(t, bus.Publish(t.Context(), events, userCreated{ID: 1}))

	testza.AssertEqual(t, 0, len(p.spans.Ended()))
	testza.AssertEqual(t, 0, len(p.taskRuns(t, nil)))
}

func TestTelemetry_EmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	p, events := probedBus(t, bus.ReplaceSlot(lakta.SlotTelemetry))

	deliver(t.Context(), t, events, failByID, userCreated{ID: 0}, userCreated{ID: 1})

	testza.AssertEqual(t, 0, len(p.spans.Ended()))
	testza.AssertEqual(t, 0, len(p.taskRuns(t, nil)))
}
