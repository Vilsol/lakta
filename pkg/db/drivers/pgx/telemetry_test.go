package pgx_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	pkgpgx "github.com/Vilsol/lakta/pkg/db/drivers/pgx"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const ordersInstance = "orders"

// Against a real database: a transaction started inside a request's span is
// one db.tx span with its statements under it, every span and every metric
// series says which instance it belongs to, and no span is named after SQL text.
func TestTelemetry_TransactionAndQueriesAreTracedAndMeasuredPerInstance(t *testing.T) {
	t.Parallel()

	dsn := startPostgresContainer(t)

	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	reader := sdkmetric.NewManualReader()

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, provider)
	testkit.WithValue[metric.MeterProvider](h, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	m := pkgpgx.NewModule(pkgpgx.WithName(ordersInstance), func(c *pkgpgx.Config) { c.DSN = dsn })
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.StartAsync(h.Ctx()))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	ctx, request := provider.Tracer("test").Start(h.Ctx(), "POST /orders")
	testza.AssertNil(t, pkgpgx.WithTxNamed(ctx, ordersInstance, func(ctx context.Context) error {
		_, err := pkgpgx.QNamed(ctx, ordersInstance).Exec(ctx, "-- name: Ping :exec\nSELECT 1")
		return err //nolint:wrapcheck // surface the raw pgx error to WithTx unchanged
	}))
	request.End()

	var tx, query sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.SpanContext().TraceID() != request.SpanContext().TraceID() || span.SpanContext().SpanID() == request.SpanContext().SpanID() {
			continue
		}

		attrs := attribute.NewSet(span.Attributes()...)
		instance, _ := attrs.Value(lakta.InstanceAttribute)
		testza.AssertEqual(t, ordersInstance, instance.AsString(), span.Name())

		switch span.Name() {
		case "db.tx":
			tx = span
		case "query Ping":
			query = span
		}
	}

	testza.AssertNotNil(t, tx)
	testza.AssertNotNil(t, query)
	if tx == nil || query == nil {
		return
	}

	testza.AssertEqual(t, request.SpanContext().SpanID(), tx.Parent().SpanID())
	testza.AssertEqual(t, tx.SpanContext().SpanID(), query.Parent().SpanID())
	testza.AssertEqual(t, codes.Unset, tx.Status().Code)

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, reader.Collect(context.Background(), &collected))

	seen := map[string]bool{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			data, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				continue
			}

			seen[m.Name] = true
			for _, dp := range data.DataPoints {
				instance, _ := dp.Attributes.Value(lakta.InstanceAttribute)
				testza.AssertEqual(t, ordersInstance, instance.AsString(), m.Name)
			}
		}
	}
	testza.AssertTrue(t, seen["db.client.query.duration"])
	testza.AssertTrue(t, seen["db.client.operation.duration"])
}
