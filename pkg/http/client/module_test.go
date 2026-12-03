package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	httpclient "github.com/Vilsol/lakta/pkg/http/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	requestIDHeader = "X-Request-Id"
	orderHeader     = "X-Order"
	baseURLKey      = "base_url"
	maxDeadlineKey  = "max_deadline"
)

func settings(values map[string]any) map[string]any {
	return map[string]any{
		"modules": map[string]any{"http": map[string]any{"client": map[string]any{config.DefaultInstanceName: values}}},
	}
}

// start runs the module in a runtime and returns the client it provides.
func start(t *testing.T, values map[string]any, opts ...httpclient.Option) (*http.Client, *testkit.Slice) {
	t.Helper()

	s := testkit.NewSlice(t, httpclient.NewModule(opts...)).WithConfig(settings(values)).Start()

	return testkit.Get[*http.Client](s), s
}

// initError returns the error the runtime stops with when the module cannot start.
func initError(t *testing.T, values map[string]any, opts ...httpclient.Option) error {
	t.Helper()

	return testkit.NewSlice(t, httpclient.NewModule(opts...)).WithConfig(settings(values)).Start().Shutdown() //nolint:wrapcheck // the tests assert on it
}

// upstream answers every request with its own path and query, and keeps the last request it saw.
type upstream struct {
	*httptest.Server

	mu   sync.Mutex
	last *http.Request
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()

	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.last = r.Clone(context.WithoutCancel(r.Context()))
		u.mu.Unlock()

		_, _ = io.WriteString(w, r.URL.RequestURI()) //nolint:gosec // a test server echoing to a test client
	}))
	t.Cleanup(u.Close)

	return u
}

func (u *upstream) header(name string) string {
	u.mu.Lock()
	defer u.mu.Unlock()

	return u.last.Header.Get(name)
}

func get(t *testing.T, client *http.Client, ctx context.Context, url string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)

	return string(body)
}

// tag appends name to the order header, so the upstream sees who ran, outermost first.
func tag(name string) httpclient.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		return httpclient.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			out := req.Clone(req.Context())
			out.Header.Add(orderHeader, name)

			return next.RoundTrip(out)
		})
	}
}

func TestBaseURL_ResolvesRequestsWithoutHost(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)

	var seen string
	client, _ := start(t, map[string]any{baseURLKey: up.URL + "/api"},
		httpclient.WithSlot(lakta.ClientSlotUser, func(next http.RoundTripper) http.RoundTripper {
			return httpclient.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				seen = req.URL.String()
				return next.RoundTrip(req)
			})
		}),
	)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/users?page=2", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())

	testza.AssertEqual(t, "/api/v1/users?page=2", string(body))
	// Entries see the URL the request goes to, and the caller's request is left as it was.
	testza.AssertEqual(t, up.URL+"/api/v1/users?page=2", seen)
	testza.AssertEqual(t, "/v1/users?page=2", req.URL.String())
}

func TestBaseURL_LeavesAbsoluteURLsAlone(t *testing.T) {
	t.Parallel()

	up, other := newUpstream(t), newUpstream(t)
	client, _ := start(t, map[string]any{baseURLKey: up.URL + "/api"})

	testza.AssertEqual(t, "/elsewhere", get(t, client, t.Context(), other.URL+"/elsewhere"))
}

func TestBaseURL_MustBeAbsolute(t *testing.T) {
	t.Parallel()

	err := initError(t, map[string]any{baseURLKey: "api.example.com/v1"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), baseURLKey)
}

func TestRequestID_IsForwarded(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, _ := start(t, nil)

	req, err := http.NewRequestWithContext(lakta.WithRequestID(t.Context(), "req-1"), http.MethodGet, up.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())

	testza.AssertEqual(t, "req-1", up.header(requestIDHeader))
	testza.AssertEqual(t, "", req.Header.Get(requestIDHeader))

	get(t, client, t.Context(), up.URL)
	testza.AssertEqual(t, "", up.header(requestIDHeader))
}

func TestRequestID_NotForwardedWhenSlotIsEmptied(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, _ := start(t, nil, httpclient.ReplaceSlot(lakta.ClientSlotRequestID))

	get(t, client, lakta.WithRequestID(t.Context(), "req-1"), up.URL)
	testza.AssertEqual(t, "", up.header(requestIDHeader))
}

func TestMaxDeadline_BodyReadableAfterDoReturns(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first ")
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, "second")
	}))
	t.Cleanup(server.Close)

	client, _ := start(t, map[string]any{maxDeadlineKey: "5s"})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	// Do has returned; the rest of the body is sent only now, late enough for
	// a cancellation fired on return to have closed the connection.
	time.Sleep(50 * time.Millisecond)
	close(release)

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())
	testza.AssertEqual(t, "first second", string(body))
}

func TestMaxDeadline_CapsTheCallBodyIncluded(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" {
			_, _ = io.WriteString(w, "first ")
			_ = http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	client, _ := start(t, map[string]any{maxDeadlineKey: "100ms"})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/headers", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req) //nolint:bodyclose // the call fails
	testza.AssertNil(t, resp)
	testza.AssertTrue(t, errors.Is(err, context.DeadlineExceeded))

	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/body", nil)
	testza.AssertNil(t, err)

	resp, err = client.Do(req)
	testza.AssertNil(t, err)

	_, err = io.ReadAll(resp.Body)
	testza.AssertTrue(t, errors.Is(err, context.DeadlineExceeded))
	testza.AssertNil(t, resp.Body.Close())
}

// recordingTransport answers every request itself and keeps the context it was called with.
type recordingTransport struct {
	ctx context.Context //nolint:containedctx // the test inspects it
	err error
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.ctx = req.Context()
	if r.err != nil {
		return nil, r.err
	}

	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
}

func TestMaxDeadline_ContextEndsWithTheBodyNotTheRoundTrip(t *testing.T) {
	t.Parallel()

	transport := &recordingTransport{}
	client, _ := start(t, nil, httpclient.WithTransport(transport))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://upstream.test/", nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	deadline, capped := transport.ctx.Deadline()
	testza.AssertTrue(t, capped)
	testza.AssertTrue(t, time.Until(deadline) <= 30*time.Second)
	testza.AssertNil(t, transport.ctx.Err())

	testza.AssertNil(t, resp.Body.Close())
	testza.AssertTrue(t, errors.Is(transport.ctx.Err(), context.Canceled))
}

func TestMaxDeadline_ContextEndsWhenTheRoundTripFails(t *testing.T) {
	t.Parallel()

	transport := &recordingTransport{err: errors.New("connection refused")}
	client, _ := start(t, nil, httpclient.WithTransport(transport))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://upstream.test/", nil)
	testza.AssertNil(t, err)

	_, err = client.Do(req) //nolint:bodyclose // the call fails
	testza.AssertTrue(t, errors.Is(err, transport.err))
	testza.AssertTrue(t, errors.Is(transport.ctx.Err(), context.Canceled))
}

// No response at all is the upstream's failure, said the way the RPC clients
// say it, unless it was the caller that gave up.
func TestErrorMapping_NoResponseIsADownstreamFailure(t *testing.T) {
	t.Parallel()

	refused := &recordingTransport{err: errors.New("connection refused")}
	client, _ := start(t, nil, httpclient.WithTransport(refused))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://upstream.test/", nil)
	testza.AssertNil(t, err)

	_, err = client.Do(req) //nolint:bodyclose // the call fails
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err))

	slow := &recordingTransport{err: context.DeadlineExceeded}
	slowClient, _ := start(t, nil, httpclient.WithTransport(slow))

	_, err = slowClient.Do(req) //nolint:bodyclose // the call fails
	testza.AssertEqual(t, apperrors.CodeDeadlineExceeded, apperrors.DownstreamCode(err))

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = client.Do(req.WithContext(cancelled)) //nolint:bodyclose // the call fails
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeCanceled, apperrors.CodeOf(err))

	bare, _ := start(t, nil, httpclient.WithTransport(refused), httpclient.ReplaceSlot(lakta.ClientSlotErrorMapping))

	_, err = bare.Do(req) //nolint:bodyclose // the call fails
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertTrue(t, errors.Is(err, refused.err))
}

func TestMaxDeadline_KeepsASoonerCallerDeadlineAndZeroMeansNoCap(t *testing.T) {
	t.Parallel()

	transport := &recordingTransport{}
	client, _ := start(t, nil, httpclient.WithTransport(transport))

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	get(t, client, ctx, "http://upstream.test/")
	callers, _ := ctx.Deadline()
	sent, _ := transport.ctx.Deadline()
	testza.AssertEqual(t, callers, sent)

	uncapped := &recordingTransport{}
	client, _ = start(t, map[string]any{maxDeadlineKey: "0s"}, httpclient.WithTransport(uncapped))

	get(t, client, t.Context(), "http://upstream.test/")
	_, capped := uncapped.ctx.Deadline()
	testza.AssertFalse(t, capped)
}

func TestSlots_OrderIsIndependentOfOptionOrder(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, _ := start(t, nil,
		httpclient.WithSlot(lakta.ClientSlotUser, tag("user")),
		httpclient.WithSlot(lakta.ClientSlotAuth, tag("auth-1")),
		httpclient.WithSlot(lakta.ClientSlotErrorMapping, tag("error_mapping")),
		httpclient.WithSlot(lakta.ClientSlotAuth, tag("auth-2")),
		httpclient.WithSlot(lakta.ClientSlotResilience, tag("resilience")),
	)

	get(t, client, t.Context(), up.URL)

	up.mu.Lock()
	defer up.mu.Unlock()

	testza.AssertEqual(t, []string{"error_mapping", "resilience", "auth-1", "auth-2", "user"}, up.last.Header.Values(orderHeader))
}

func TestSlots_ReplaceDiscardsEarlierEntries(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	client, _ := start(t, nil,
		httpclient.WithSlot(lakta.ClientSlotAuth, tag("dropped")),
		httpclient.ReplaceSlot(lakta.ClientSlotAuth, tag("kept-1"), tag("kept-2")),
	)

	get(t, client, t.Context(), up.URL)

	up.mu.Lock()
	defer up.mu.Unlock()

	testza.AssertEqual(t, []string{"kept-1", "kept-2"}, up.last.Header.Values(orderHeader))
}

type apiKey struct{ value string }

func TestSlots_ConstructorEntryIsResolvedFromDI(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	m := httpclient.NewModule(httpclient.WithSlot(lakta.ClientSlotAuth, func(key *apiKey) httpclient.Middleware {
		return func(next http.RoundTripper) http.RoundTripper {
			return httpclient.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				out := req.Clone(req.Context())
				out.Header.Set("X-Api-Key", key.value)

				return next.RoundTrip(out)
			})
		}
	}))

	s := testkit.Mock(testkit.NewSlice(t, m), &apiKey{value: "secret"}).Start()

	get(t, testkit.Get[*http.Client](s), t.Context(), up.URL)
	testza.AssertEqual(t, "secret", up.header("X-Api-Key"))
}

func TestSlots_RequiredEmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	err := initError(t, nil, httpclient.WithRequiredSlots(lakta.ClientSlotAuth, lakta.ClientSlotRequestID))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth")

	// The deadline slot holds nothing once the cap is off.
	err = initError(t, map[string]any{maxDeadlineKey: "0s"}, httpclient.WithRequiredSlots(lakta.ClientSlotDeadline))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "deadline")

	testza.AssertNil(t, initError(t, nil,
		httpclient.WithRequiredSlots(lakta.ClientSlotAuth),
		httpclient.WithSlot(lakta.ClientSlotAuth, tag("auth")),
	))
}

func TestSlots_RejectWhatIsNotAMiddleware(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { httpclient.WithSlot(lakta.ClientSlotUser, http.DefaultTransport) })
	testza.AssertPanics(t, func() { httpclient.ReplaceSlot(lakta.ClientSlotUser, func() string { return "" }) })
}

func TestTelemetry_UsesTheProvidersFromDI(t *testing.T) {
	t.Parallel()

	up := newUpstream(t)
	spans := tracetest.NewSpanRecorder()
	metrics := sdkmetric.NewManualReader()

	s := testkit.NewSlice(t, httpclient.NewModule(httpclient.WithName("billing")))
	testkit.Mock[oteltrace.TracerProvider](s, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	testkit.Mock[otelmetric.MeterProvider](s, sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)))
	s.WithConfig(map[string]any{
		"modules": map[string]any{"http": map[string]any{"client": map[string]any{"billing": map[string]any{baseURLKey: up.URL}}}},
	}).Start()

	get(t, testkit.Get[*http.Client](s), t.Context(), "/v1/invoices")

	ended := spans.Ended()
	testza.AssertEqual(t, 1, len(ended))
	testza.AssertEqual(t, oteltrace.SpanKindClient, ended[0].SpanKind())

	attrs := map[string]string{}
	for _, kv := range ended[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsString()
	}
	testza.AssertEqual(t, "billing", attrs[lakta.InstanceAttribute])
	// The span describes the resolved URL, not the host-less one the caller wrote.
	testza.AssertEqual(t, up.URL+"/v1/invoices", attrs["url.full"])

	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, metrics.Collect(t.Context(), &collected))

	var instances []string
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			if !ok || m.Name != "http.client.request.duration" {
				continue
			}
			for _, point := range histogram.DataPoints {
				instance, _ := point.Attributes.Value(lakta.InstanceAttribute)
				instances = append(instances, instance.AsString())
			}
		}
	}
	testza.AssertEqual(t, []string{"billing"}, instances)
}

func TestWithTransport_RefusesNativeSettings(t *testing.T) {
	t.Parallel()

	err := initError(t, map[string]any{"native": map[string]any{"max_idle_conns": 10}}, httpclient.WithTransport(&recordingTransport{}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "WithTransport")
}

func TestShutdown_ClosesIdleConnections(t *testing.T) {
	t.Parallel()

	closed := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	client, s := start(t, nil)
	get(t, client, t.Context(), server.URL)

	select {
	case <-closed:
		t.Fatal("the connection should stay open for reuse until shutdown")
	case <-time.After(50 * time.Millisecond):
	}

	testza.AssertNil(t, s.Shutdown())

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown left the idle connection open")
	}
}
