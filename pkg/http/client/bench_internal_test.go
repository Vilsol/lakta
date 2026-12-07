package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	benchURL       = "https://upstream.internal/v1/things"
	benchRequestID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
)

var errRefused = errors.New("connection refused")

// defaultClientSlots are the slots a default client fills.
func defaultClientSlots() []lakta.ClientSlot {
	return []lakta.ClientSlot{lakta.ClientSlotTelemetry, lakta.ClientSlotRequestID, lakta.ClientSlotErrorMapping, lakta.ClientSlotDeadline}
}

// stub answers every request with an empty 200, or with fail.
func stub(fail error) http.RoundTripper {
	return RoundTripperFunc(func(*http.Request) (*http.Response, error) {
		if fail != nil {
			return nil, fail
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
}

// laktaTransport is the module's pipeline around a stub transport, built by
// Init with what provide put in DI.
func laktaTransport(tb testing.TB, fail error, provide func(ctx context.Context), options ...Option) http.RoundTripper {
	tb.Helper()

	ctx := lakta.NewContext(context.Background())
	if provide != nil {
		provide(ctx)
	}

	m := NewModule(append([]Option{WithTransport(stub(fail))}, options...)...)
	if err := lakta.InitModule(ctx, m); err != nil {
		tb.Fatal(err)
	}

	client, err := lakta.Invoke[*http.Client](ctx)
	testza.AssertNil(tb, err)

	return client.Transport
}

// unsampledTracing provides a real SDK provider that records nothing, which
// the telemetry slot takes from DI.
func unsampledTracing(ctx context.Context) {
	lakta.ProvideValue[oteltrace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
}

// servedRequest is the context of a call made while serving a request: it
// carries the request's ID, which the client forwards.
func servedRequest() context.Context {
	return lakta.WithRequestID(context.Background(), benchRequestID)
}

func benchRequest(tb testing.TB, ctx context.Context, target string) *http.Request {
	tb.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	testza.AssertNil(tb, err)

	return req
}

func benchRoundTrip(b *testing.B, rt http.RoundTripper, req *http.Request, wantFailure bool) {
	b.Helper()

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		resp, err := rt.RoundTrip(req)
		if (err != nil) != wantFailure {
			b.Fatalf("got %v, want failure: %v", err, wantFailure)
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
	}
}

// BenchmarkRoundTrip is one round trip over a stub transport: the stub alone,
// the module's pipeline as it comes, and the pipeline with one default slot
// emptied at a time.
func BenchmarkRoundTrip(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchRoundTrip(b, stub(nil), benchRequest(b, servedRequest(), benchURL), false) })
	b.Run("defaults", func(b *testing.B) {
		benchRoundTrip(b, laktaTransport(b, nil, nil), benchRequest(b, servedRequest(), benchURL), false)
	})
	b.Run("defaults_no_request_id", func(b *testing.B) {
		benchRoundTrip(b, laktaTransport(b, nil, nil), benchRequest(b, context.Background(), benchURL), false)
	})
	b.Run("defaults_caller_deadline", func(b *testing.B) {
		ctx, cancel := context.WithTimeout(servedRequest(), defaultMaxDeadline/2)
		defer cancel()

		benchRoundTrip(b, laktaTransport(b, nil, nil), benchRequest(b, ctx, benchURL), false)
	})
	b.Run("defaults_base_url", func(b *testing.B) {
		rt := laktaTransport(b, nil, nil, func(c *Config) { c.BaseURL = "https://upstream.internal/v1" })
		benchRoundTrip(b, rt, benchRequest(b, servedRequest(), "/things"), false)
	})
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) {
		benchRoundTrip(b, laktaTransport(b, nil, unsampledTracing), benchRequest(b, servedRequest(), benchURL), false)
	})

	for _, slot := range defaultClientSlots() {
		b.Run("without_"+slot.String(), func(b *testing.B) {
			benchRoundTrip(b, laktaTransport(b, nil, nil, ReplaceSlot(slot)), benchRequest(b, servedRequest(), benchURL), false)
		})
	}
}

// BenchmarkRoundTripFailed is the round trip that gets no response, which the
// error mapping slot turns into a DownstreamError.
func BenchmarkRoundTripFailed(b *testing.B) {
	b.Run("bare", func(b *testing.B) {
		benchRoundTrip(b, stub(errRefused), benchRequest(b, servedRequest(), benchURL), true)
	})
	b.Run("defaults", func(b *testing.B) {
		benchRoundTrip(b, laktaTransport(b, errRefused, nil), benchRequest(b, servedRequest(), benchURL), true)
	})
}

// slotCall is one default middleware called directly around the stub.
type slotCall struct {
	name string
	rt   http.RoundTripper
	req  *http.Request
}

const (
	callTelemetry       = "telemetry"
	callTelemetryNamed  = "telemetry_named"
	callRequestID       = "request_id"
	callRequestIDAbsent = "request_id_absent"
	callErrorMapping    = "error_mapping"
	callDeadline        = "deadline"
	callDeadlineOwn     = "deadline_caller_has_one"
	callBaseURL         = "base_url"
)

func slotCalls(tb testing.TB, fail error) []slotCall {
	tb.Helper()

	withDeadline, cancel := context.WithTimeout(servedRequest(), defaultMaxDeadline/2)
	tb.Cleanup(cancel)

	base, err := url.Parse("https://upstream.internal/v1")
	testza.AssertNil(tb, err)

	served := benchRequest(tb, servedRequest(), benchURL)
	next := stub(fail)

	// No otel module: the global providers, which record nothing.
	config := NewDefaultConfig()
	telemetry, err := newTelemetry(
		&config, lakta.Optional[oteltrace.TracerProvider]{}, lakta.Optional[otelmetric.MeterProvider]{}, lakta.Optional[propagation.TextMapPropagator]{},
	)
	testza.AssertNil(tb, err)

	return []slotCall{
		{name: callTelemetry, rt: telemetry(next), req: served},
		{name: callTelemetryNamed, rt: telemetry(next), req: benchRequest(tb, WithProcedure(servedRequest(), "GET /things"), benchURL)},
		{name: callRequestID, rt: forwardRequestID(next), req: served},
		{name: callRequestIDAbsent, rt: forwardRequestID(next), req: benchRequest(tb, context.Background(), benchURL)},
		{name: callErrorMapping, rt: mapTransportFailure(next), req: served},
		{name: callDeadline, rt: capDeadline(defaultMaxDeadline, next), req: served},
		{name: callDeadlineOwn, rt: capDeadline(defaultMaxDeadline, next), req: benchRequest(tb, withDeadline, benchURL)},
		{name: callBaseURL, rt: resolveBaseURL(base, next), req: benchRequest(tb, servedRequest(), "/things")},
	}
}

func (c slotCall) run() error {
	resp, err := c.rt.RoundTrip(c.req)
	if err != nil {
		return err //nolint:wrapcheck // the caller looks at it as it is
	}

	return resp.Body.Close() //nolint:wrapcheck // http.NoBody, or the deadline's wrapper around it
}

// BenchmarkSlot is each default middleware on its own; the stub's response is
// one allocation of each.
func BenchmarkSlot(b *testing.B) {
	for _, call := range slotCalls(b, nil) {
		b.Run(call.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := call.run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	for _, call := range slotCalls(b, errRefused) {
		if call.name != callErrorMapping {
			continue
		}

		b.Run(call.name+"_failed", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if apperrors.DownstreamCode(call.run()) != apperrors.CodeUnavailable {
					b.Fatal("the round trip must fail as a downstream UNAVAILABLE")
				}
			}
		})
	}
}
