package connect

import (
	"bytes"
	"context"
	stderrors "errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	testv1 "github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1"
	"github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1/testv1connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
)

const (
	benchMessage   = "bench"
	benchInboundID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	noSuchThing    = "no such thing"
)

// defaultSlotList are the slots a default server fills.
func defaultSlotList() []Slot {
	return []Slot{SlotTelemetry, SlotRequestID, SlotAccessLog, SlotErrorBoundary, SlotRecovery, SlotDeadline, SlotValidate}
}

// formattingLogger writes every record as JSON to nowhere. A service logs its
// access line for every request, so formatting it is part of what a request
// costs; discardLogger is the same pipeline with the level off.
func formattingLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // slog.DiscardHandler would skip the formatting being measured
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// unsampledTracing puts a real SDK provider that records nothing into DI,
// where the telemetry slot takes it from: what tracing costs a service that
// samples a call out.
func unsampledTracing(ctx context.Context) {
	lakta.ProvideValue[oteltrace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))
}

type benchEcho struct {
	testv1connect.UnimplementedEchoServiceHandler

	fail error
}

func (s benchEcho) Echo(_ context.Context, req *connect.Request[testv1.EchoRequest]) (*connect.Response[testv1.EchoResponse], error) {
	if s.fail != nil {
		return nil, s.fail
	}
	return connect.NewResponse(&testv1.EchoResponse{Message: req.Msg.GetMessage()}), nil
}

// bareHandler is the generated handler with no interceptors.
func bareHandler(fail error) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(testv1connect.NewEchoServiceHandler(benchEcho{fail: fail}))

	return mux
}

// benchModule initializes a server module the way the runtime does and
// returns it with the context its requests are served under.
func benchModule(tb testing.TB, logger *slog.Logger, fail error, options ...Option) (*Module, context.Context) {
	tb.Helper()

	ctx := benchContext(logger)

	return benchModuleIn(tb, ctx, fail, options...), ctx
}

func benchContext(logger *slog.Logger) context.Context {
	return slox.Into(lakta.NewContext(context.Background()), logger)
}

// benchModuleIn initializes the module against ctx, whose DI the slot
// constructors resolve their parameters from.
func benchModuleIn(tb testing.TB, ctx context.Context, fail error, options ...Option) *Module {
	tb.Helper()

	m := NewModule(append([]Option{
		WithService(func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
			return testv1connect.NewEchoServiceHandler(benchEcho{fail: fail}, opts...)
		}),
	}, options...)...)
	testza.AssertNil(tb, lakta.InitModule(ctx, m))

	return m
}

// discardResponse is an http.ResponseWriter that keeps the status and drops
// the rest, so the benchmark measures the handler and not a recorder.
type discardResponse struct {
	header http.Header
	status int
}

func (w *discardResponse) Header() http.Header { return w.header }

func (w *discardResponse) WriteHeader(status int) { w.status = status }

func (w *discardResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(p), nil
}

type replayBody struct{ bytes.Reader }

func (*replayBody) Close() error { return nil }

// benchServe sends one Connect unary request after another straight into
// handler: no listener, no client.
func benchServe(b *testing.B, ctx context.Context, handler http.Handler, wantStatus int) {
	b.Helper()

	payload, err := proto.Marshal(&testv1.EchoRequest{Message: benchMessage})
	testza.AssertNil(b, err)

	body := &replayBody{}
	req := (&http.Request{
		Method:        http.MethodPost,
		URL:           &url.URL{Path: testv1connect.EchoServiceEchoProcedure},
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/proto"}, "Connect-Protocol-Version": {"1"}},
		Body:          body,
		ContentLength: int64(len(payload)),
		Host:          "bench",
	}).WithContext(ctx)
	w := &discardResponse{header: http.Header{}}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		body.Reset(payload)
		req.Body = body
		clear(w.header)
		w.status = 0

		handler.ServeHTTP(w, req)

		if w.status != wantStatus {
			b.Fatalf("got status %d, want %d", w.status, wantStatus)
		}
	}
}

func benchLakta(b *testing.B, logger *slog.Logger, fail error, wantStatus int, options ...Option) {
	b.Helper()

	m, ctx := benchModule(b, logger, fail, options...)
	benchServe(b, ctx, m.handler, wantStatus)
}

// BenchmarkUnary is one Connect unary request served through ServeHTTP: the
// generated handler alone, the module as it comes, and the module with one
// default slot emptied at a time.
func BenchmarkUnary(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchServe(b, context.Background(), bareHandler(nil), http.StatusOK) })
	b.Run("defaults", func(b *testing.B) { benchLakta(b, formattingLogger(), nil, http.StatusOK) })
	b.Run("defaults_log_off", func(b *testing.B) { benchLakta(b, discardLogger(), nil, http.StatusOK) })
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) {
		ctx := benchContext(formattingLogger())
		unsampledTracing(ctx)

		benchServe(b, ctx, benchModuleIn(b, ctx, nil).handler, http.StatusOK)
	})
	b.Run("defaults_default_deadline", func(b *testing.B) {
		benchLakta(b, formattingLogger(), nil, http.StatusOK, func(c *Config) { c.DefaultDeadline = time.Minute })
	})

	for _, slot := range defaultSlotList() {
		b.Run("without_"+slot.String(), func(b *testing.B) {
			benchLakta(b, formattingLogger(), nil, http.StatusOK, ReplaceSlot(slot))
		})
	}
}

// BenchmarkUnaryNotFound is the failing call: the error is rendered with its
// details and logged by the boundary, then logged again by the access log.
func BenchmarkUnaryNotFound(b *testing.B) {
	b.Run("bare", func(b *testing.B) {
		fail := connect.NewError(connect.CodeNotFound, stderrors.New(noSuchThing))
		benchServe(b, context.Background(), bareHandler(fail), http.StatusNotFound)
	})
	b.Run("defaults", func(b *testing.B) {
		benchLakta(b, formattingLogger(), apperrors.NotFound(noSuchThing), http.StatusNotFound)
	})
	b.Run("defaults_log_off", func(b *testing.B) {
		benchLakta(b, discardLogger(), apperrors.NotFound(noSuchThing), http.StatusNotFound)
	})
}

// slotCall is one default slot entry called directly, with nothing around it.
type slotCall struct {
	name string
	run  func() error
}

const (
	callRequestIDInbound = "request_id_inbound"
	callHTTPMiddlewares  = "http_middlewares"
)

// slotCalls returns each default interceptor as a direct call whose handler
// returns fail.
func slotCalls(tb testing.TB, logger *slog.Logger, fail error) []slotCall {
	tb.Helper()

	m, ctx := benchModule(tb, logger, fail)

	resp := connect.NewResponse(&testv1.EchoResponse{Message: benchMessage})
	next := func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		if fail != nil {
			return nil, fail
		}
		return resp, nil
	}

	calls := make([]slotCall, 0, len(defaultSlotList())+2)
	add := func(name string, interceptor connect.Interceptor, req connect.AnyRequest) {
		unary := interceptor.WrapUnary(next)
		calls = append(calls, slotCall{name: name, run: func() error {
			_, err := unary(ctx, req)
			return err
		}})
	}

	for _, slot := range defaultSlotList() {
		values, err := m.config.Slots.At(slot)[0].Call(ctx, &m.config)
		testza.AssertNil(tb, err)

		interceptor, ok := lakta.As[connect.Interceptor](values[0])
		testza.AssertTrue(tb, ok)
		add(slot.String(), interceptor, connect.NewRequest(&testv1.EchoRequest{Message: benchMessage}))
	}

	inbound := connect.NewRequest(&testv1.EchoRequest{Message: benchMessage})
	inbound.Header().Set(RequestIDHeader, benchInboundID)
	add(callRequestIDInbound, requestIDInterceptor{}, inbound)

	// What the module puts around the mux, for a plaintext request to a unary
	// procedure: the peer check and the body limits.
	procedure := testv1connect.EchoServiceEchoProcedure
	middlewares := m.config.peerMiddleware(m.config.limitsMiddleware(map[string]bool{procedure: true}, http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) {},
	)))
	w := &discardResponse{header: http.Header{}}
	httpReq := (&http.Request{Method: http.MethodPost, URL: &url.URL{Path: procedure}, Header: http.Header{}}).WithContext(ctx)
	calls = append(calls, slotCall{name: callHTTPMiddlewares, run: func() error {
		middlewares.ServeHTTP(w, httpReq)
		return fail
	}})

	return calls
}

// BenchmarkSlot is each default interceptor on its own.
func BenchmarkSlot(b *testing.B) {
	for _, call := range slotCalls(b, formattingLogger(), nil) {
		b.Run(call.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := call.run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	// The access log sits outside the boundary and sees the rendered error;
	// the boundary sees what the handler returned.
	failures := map[string]error{
		SlotAccessLog.String():     connect.NewError(connect.CodeNotFound, stderrors.New(noSuchThing)),
		SlotErrorBoundary.String(): apperrors.NotFound(noSuchThing),
	}
	for name, fail := range failures {
		for _, call := range slotCalls(b, formattingLogger(), fail) {
			if call.name != name {
				continue
			}

			b.Run(call.name+"_not_found", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := call.run(); err == nil {
						b.Fatal("the call must fail")
					}
				}
			})
		}
	}
}
