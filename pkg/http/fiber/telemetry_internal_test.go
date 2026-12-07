package fiberserver

import (
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// A failed request is measured once the error handler has rendered it, before
// the response is written: whoever reads the response finds its telemetry
// complete, and fasthttp closing the request's values has nothing left to end.
func TestTelemetry_FailedRequestIsEndedAtTheBoundary(t *testing.T) {
	t.Parallel()

	spans, reader := tracetest.NewSpanRecorder(), sdkmetric.NewManualReader()

	ctx := slox.Into(lakta.NewContext(t.Context()), slog.New(slog.DiscardHandler))
	lakta.ProvideValue[oteltrace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	lakta.ProvideValue[metric.MeterProvider](ctx, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	m := NewModule(WithRouter(benchRoutes))
	injectRuntimeCtx(m, ctx)
	testza.AssertNoError(t, lakta.InitModule(ctx, m))

	fctx := benchRequestCtx(fiber.MethodGet, "/missing/42", "")
	m.server.Handler()(fctx)
	testza.AssertEqual(t, fiber.StatusNotFound, fctx.Response.StatusCode())
	testza.AssertLen(t, spans.Ended(), 1)

	fctx.ResetUserValues()

	var collected metricdata.ResourceMetrics
	testza.AssertNoError(t, reader.Collect(t.Context(), &collected))

	measured := uint64(0)
	for _, m := range collected.ScopeMetrics[0].Metrics {
		if data, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == telemetry.MetricServerDuration {
			measured += data.DataPoints[0].Count
		}
	}
	testza.AssertEqual(t, uint64(1), measured)
}
