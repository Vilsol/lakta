package pgx

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const getOrder = "-- name: GetOrder :one\nSELECT total FROM orders WHERE id = $1"

// probe is the providers an otel module would put in DI, keeping what the pgx
// module emits to them.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer trace.Tracer
}

func newProbe(t *testing.T) (*probe, *testkit.Harness) {
	t.Helper()

	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))
	p.tracer = provider.Tracer("test")

	h := testkit.NewHarness(t)
	testkit.WithValue[trace.TracerProvider](h, provider)
	testkit.WithValue[metric.MeterProvider](h, sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)))

	return p, h
}

// instances returns the lakta.instance of every series of each histogram.
func (p *probe) instances(t *testing.T) map[string][]string {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(context.Background(), &collected))

	instances := map[string][]string{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			data, ok := m.Data.(metricdata.Histogram[float64])
			if !ok {
				continue
			}
			for _, dp := range data.DataPoints {
				instance, _ := dp.Attributes.Value(lakta.InstanceAttribute)
				instances[m.Name] = append(instances[m.Name], instance.AsString())
			}
		}
	}

	return instances
}

func spanAttr(span sdktrace.ReadOnlySpan, key string) string {
	attrs := attribute.NewSet(span.Attributes()...)
	value, _ := attrs.Value(attribute.Key(key))

	return value.AsString()
}

// The pool does not dial in Init, so the tracers the module gives pgx can be
// driven without a database.
func TestModule_QueryTelemetryGoesToTheProvidersInDIWithTheInstance(t *testing.T) {
	t.Parallel()

	p, h := newProbe(t)
	m := NewModule(WithName(replica), func(c *Config) {
		c.DSN = "postgres://app:secret@127.0.0.1:1/orders"
		// pgx's own query log reads the connection, and there is none here.
		c.LogLevel = "none"
	})
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	tracer := m.poolConfig.ConnConfig.Tracer

	ctx, request := p.tracer.Start(t.Context(), "GET /orders/:id")
	ctx = tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: getOrder})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	request.End()

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 2)

	query := spans[0]
	// The name is the bounded query name; the statement is an attribute.
	testza.AssertEqual(t, "query GetOrder", query.Name())
	testza.AssertEqual(t, trace.SpanKindClient, query.SpanKind())
	testza.AssertEqual(t, request.SpanContext().SpanID(), query.Parent().SpanID())
	testza.AssertEqual(t, replica, spanAttr(query, lakta.InstanceAttribute))
	testza.AssertEqual(t, getOrder, spanAttr(query, "db.query.text"))

	testza.AssertEqual(t, map[string][]string{
		"db.client.query.duration":     {replica},
		"db.client.operation.duration": {replica},
	}, p.instances(t))
}

func TestStartTxSpan_UsesTheProviderInDIAndCarriesTheInstance(t *testing.T) {
	t.Parallel()

	p, h := newProbe(t)

	_, span := startTxSpan(h.Ctx(), replica, true, pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly})
	setOutcome(span, outcomeCommit)
	span.End()

	spans := p.spans.Ended()
	testza.AssertLen(t, spans, 1)
	testza.AssertEqual(t, "db.tx", spans[0].Name())
	testza.AssertEqual(t, attribute.NewSet(
		attribute.String(lakta.InstanceAttribute, replica),
		attribute.Bool("db.tx.nested", true),
		attribute.String("db.tx.isolation", "serializable"),
		attribute.Bool("db.tx.read_only", true),
		attribute.String("db.tx.outcome", outcomeCommit),
	), attribute.NewSet(spans[0].Attributes()...))
}
