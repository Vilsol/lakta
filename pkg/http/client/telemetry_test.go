package httpclient_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	httpclient "github.com/Vilsol/lakta/pkg/http/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	billing        = "billing"
	transportHTTP  = "http"
	traceparent    = "Traceparent"
	invoicePattern = "GET /invoices/:id"
	statusAttr     = "http.response.status_code"
)

// probe collects what the client emits, given to it through DI as the otel
// module would.
type probe struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	tracer oteltrace.TracerProvider
}

// point is one series of the client duration histogram.
type point struct {
	attrs map[string]string
	count uint64
	sum   float64
}

// startProbed runs a client instance named billing with a probe behind it.
func startProbed(t *testing.T, values map[string]any, opts ...httpclient.Option) (*http.Client, *probe) {
	t.Helper()

	p := &probe{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	p.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.spans))

	s := testkit.NewSlice(t, httpclient.NewModule(append([]httpclient.Option{httpclient.WithName(billing)}, opts...)...))
	testkit.Mock(s, p.tracer)
	testkit.Mock[otelmetric.MeterProvider](s, sdkmetric.NewMeterProvider(sdkmetric.WithReader(p.reader)))
	testkit.Mock[propagation.TextMapPropagator](s, propagation.TraceContext{})
	s.WithConfig(map[string]any{
		"modules": map[string]any{transportHTTP: map[string]any{"client": map[string]any{billing: values}}},
	}).Start()

	return testkit.Get[*http.Client](s), p
}

func (p *probe) points(t *testing.T) []point {
	t.Helper()

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, p.reader.Collect(t.Context(), &collected))

	var points []point
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			// The client emits this one metric and nothing else.
			testza.AssertEqual(t, telemetry.MetricClientDuration, m.Name)

			data, ok := m.Data.(metricdata.Histogram[float64])
			testza.AssertTrue(t, ok)
			for _, dp := range data.DataPoints {
				attrs := map[string]string{}
				for _, kv := range dp.Attributes.ToSlice() {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				points = append(points, point{attrs: attrs, count: dp.Count, sum: dp.Sum})
			}
		}
	}

	return points
}

func measured(procedure, code string) map[string]string {
	return map[string]string{
		telemetry.AttrTransport: transportHTTP, telemetry.AttrInstance: billing,
		telemetry.AttrProcedure: procedure, telemetry.AttrCode: code,
	}
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]string {
	attrs := map[string]string{}
	for _, kv := range span.Attributes() {
		attrs[string(kv.Key)] = kv.Value.String()
	}

	return attrs
}

func exceptions(span sdktrace.ReadOnlySpan) int {
	count := 0
	for _, event := range span.Events() {
		if event.Name == "exception" {
			count++
		}
	}

	return count
}

// statusUpstream answers /status/<code> with that status and everything else
// with 200, and counts the requests it saw.
func statusUpstream(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var seen atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if status, err := strconv.Atoi(r.PathValue("code")); err == nil {
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, "body")
	}))
	mux := http.NewServeMux()
	mux.Handle("/status/{code}", server.Config.Handler)
	mux.Handle("/", server.Config.Handler)
	server.Config.Handler = mux
	t.Cleanup(server.Close)

	return server, &seen
}

func TestTelemetry_MeasuresACallUnderItsMethodByDefault(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, p := startProbed(t, map[string]any{baseURLKey: up.URL + "/api"})

	ctx, parent := p.tracer.Tracer("test").Start(t.Context(), "handler")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/invoices/42?token=secret", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())
	parent.End()

	points := p.points(t)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, uint64(1), points[0].count)
	// The path holds an ID: the method alone is what the call is measured under.
	testza.AssertEqual(t, measured(http.MethodGet, telemetry.CodeOK), points[0].attrs)

	span := p.spans.Ended()[0]
	testza.AssertEqual(t, http.MethodGet, span.Name())
	testza.AssertEqual(t, oteltrace.SpanKindClient, span.SpanKind())
	testza.AssertEqual(t, codes.Unset, span.Status().Code)
	testza.AssertEqual(t, parent.SpanContext().SpanID(), span.Parent().SpanID())

	host, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	testza.AssertNil(t, err)
	attrs := spanAttrs(span)
	testza.AssertEqual(t, http.MethodGet, attrs["http.request.method"])
	testza.AssertEqual(t, host, attrs["server.address"])
	testza.AssertEqual(t, port, attrs["server.port"])
	// The resolved URL, without the query string.
	testza.AssertEqual(t, up.URL+"/api/v1/invoices/42", attrs["url.full"])
	testza.AssertEqual(t, "200", attrs[statusAttr])
	testza.AssertEqual(t, billing, attrs[telemetry.AttrInstance])
	testza.AssertEqual(t, telemetry.CodeOK, attrs[telemetry.AttrCode])

	// The callee continues the trace; the caller's request is left as it was.
	testza.AssertContains(t, up.header(traceparent), span.SpanContext().TraceID().String()+"-"+span.SpanContext().SpanID().String())
	testza.AssertEqual(t, "", req.Header.Get(traceparent))
}

func TestTelemetry_UserInfoIsNotRecorded(t *testing.T) {
	t.Parallel()

	transport := &recordingTransport{}
	client, p := startProbed(t, nil, httpclient.WithTransport(transport))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://jane:hunter2@upstream.test/v1?key=k", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())

	attrs := spanAttrs(p.spans.Ended()[0])
	testza.AssertEqual(t, "https://upstream.test/v1", attrs["url.full"])
	testza.AssertEqual(t, "upstream.test", attrs["server.address"])
	testza.AssertEqual(t, "443", attrs["server.port"])
}

func TestTelemetry_WithProcedureNamesTheCall(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, p := startProbed(t, map[string]any{baseURLKey: up.URL + "/api"})

	get(t, client, httpclient.WithProcedure(t.Context(), invoicePattern), "/invoices/42")
	get(t, client, httpclient.WithProcedure(t.Context(), invoicePattern), "/invoices/43")

	points := p.points(t)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, uint64(2), points[0].count)
	testza.AssertEqual(t, measured(invoicePattern, telemetry.CodeOK), points[0].attrs)

	span := p.spans.Ended()[0]
	testza.AssertEqual(t, invoicePattern, span.Name())
	testza.AssertEqual(t, invoicePattern, spanAttrs(span)[telemetry.AttrProcedure])
}

func TestTelemetry_AMethodNetHTTPDoesNotNameIsNotALabel(t *testing.T) {
	t.Parallel()

	client, p := startProbed(t, nil, httpclient.WithTransport(&recordingTransport{}))

	req, err := http.NewRequestWithContext(t.Context(), "PURGE", "http://upstream.test/", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())

	testza.AssertEqual(t, measured("_OTHER", telemetry.CodeOK), p.points(t)[0].attrs)
}

func TestTelemetry_TheStatusDecidesTheCode(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		status int
		code   apperrors.Code
	}{
		"not found":   {http.StatusNotFound, apperrors.CodeNotFound},
		"unavailable": {http.StatusServiceUnavailable, apperrors.CodeUnavailable},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			up, _ := statusUpstream(t)
			client, p := startProbed(t, nil)

			get(t, client, t.Context(), up.URL+"/status/"+strconv.Itoa(tt.status))

			points := p.points(t)
			testza.AssertLen(t, points, 1)
			testza.AssertEqual(t, measured(http.MethodGet, string(tt.code)), points[0].attrs)

			// To a client any call that did not succeed has failed. A response
			// is not an error, so there is none to record.
			span := p.spans.Ended()[0]
			testza.AssertEqual(t, codes.Error, span.Status().Code)
			testza.AssertEqual(t, string(tt.code), span.Status().Description)
			testza.AssertEqual(t, strconv.Itoa(tt.status), spanAttrs(span)[statusAttr])
			testza.AssertEqual(t, 0, exceptions(span))
		})
	}
}

func TestTelemetry_ACallWithoutAResponseIsTheUpstreamUnavailable(t *testing.T) {
	t.Parallel()

	up, _ := statusUpstream(t)
	up.Close()

	client, p := startProbed(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, up.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req) //nolint:bodyclose // the call fails
	testza.AssertNil(t, resp)
	testza.AssertNotNil(t, err)

	points := p.points(t)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, measured(http.MethodGet, string(apperrors.CodeUnavailable)), points[0].attrs)

	span := p.spans.Ended()[0]
	testza.AssertEqual(t, codes.Error, span.Status().Code)
	testza.AssertEqual(t, 1, exceptions(span))
	_, answered := spanAttrs(span)[statusAttr]
	testza.AssertFalse(t, answered)
}

func TestTelemetry_LastsUntilTheBodyIsClosed(t *testing.T) {
	t.Parallel()

	const bodyDelay = 100 * time.Millisecond

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first ")
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, "second")
	}))
	t.Cleanup(server.Close)

	client, p := startProbed(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	// The headers are in and Do has returned, but the call is not over.
	testza.AssertLen(t, p.spans.Ended(), 0)
	testza.AssertLen(t, p.points(t), 0)

	time.Sleep(bodyDelay)
	close(release)

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "first second", string(body))
	testza.AssertLen(t, p.spans.Ended(), 0)

	testza.AssertNil(t, resp.Body.Close())
	// A second Close is not a second call.
	_ = resp.Body.Close()

	testza.AssertLen(t, p.spans.Ended(), 1)
	points := p.points(t)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, uint64(1), points[0].count)
	testza.AssertTrue(t, points[0].sum >= bodyDelay.Seconds(), "the duration %vs must cover reading the body", points[0].sum)
}

func TestTelemetry_AResponseWithoutABodyEndsAtOnce(t *testing.T) {
	t.Parallel()

	up, _ := statusUpstream(t)
	// Without a deadline cap: the deadline slot gives every response a body
	// of its own to close.
	client, p := startProbed(t, map[string]any{maxDeadlineKey: "0s"})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, up.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	testza.AssertLen(t, p.spans.Ended(), 1)
	testza.AssertEqual(t, measured(http.MethodHead, telemetry.CodeOK), p.points(t)[0].attrs)
	testza.AssertNil(t, resp.Body.Close())
}

// retryOnce sends a request again when its first answer is a 503.
func retryOnce(next http.RoundTripper) http.RoundTripper {
	return httpclient.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
			return resp, err //nolint:wrapcheck // a test double passing the answer on
		}
		_ = resp.Body.Close()

		retry := req.Clone(req.Context())
		retry.URL.Path = "/"

		return next.RoundTrip(retry)
	})
}

func TestTelemetry_ARetriedCallIsOneMeasurement(t *testing.T) {
	t.Parallel()

	up, seen := statusUpstream(t)
	client, p := startProbed(t, nil, httpclient.WithSlot(lakta.ClientSlotResilience, retryOnce))

	get(t, client, t.Context(), up.URL+"/status/503")

	testza.AssertEqual(t, int32(2), seen.Load())
	testza.AssertLen(t, p.spans.Ended(), 1)

	points := p.points(t)
	testza.AssertLen(t, points, 1)
	testza.AssertEqual(t, uint64(1), points[0].count)
	testza.AssertEqual(t, measured(http.MethodGet, telemetry.CodeOK), points[0].attrs)
}

func TestTelemetry_AnEmptiedSlotEmitsNothing(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, p := startProbed(t, nil, httpclient.ReplaceSlot(lakta.ClientSlotTelemetry))

	get(t, client, t.Context(), up.URL)

	testza.AssertLen(t, p.spans.Ended(), 0)
	testza.AssertLen(t, p.points(t), 0)
	testza.AssertEqual(t, "", up.header(traceparent))
}
