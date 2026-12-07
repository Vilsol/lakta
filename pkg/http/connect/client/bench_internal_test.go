package connectclient

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	benchBaseURL   = "http://bench"
	benchProcedure = "/bench.v1.Bench/Echo"
	benchRequestID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	benchToken     = "bench-token"

	benchCompressMinBytes = 1024
)

type echoClient = connect.Client[wrapperspb.StringValue, wrapperspb.StringValue]

// defaultClientSlots are the slots a default client fills.
func defaultClientSlots() []lakta.ClientSlot {
	return []lakta.ClientSlot{
		lakta.ClientSlotTelemetry, lakta.ClientSlotRequestID, lakta.ClientSlotErrorMapping, lakta.ClientSlotDeadline, lakta.ClientSlotAuth,
	}
}

// notFound is what a lakta server answers for apperrors.NotFound: the code,
// the message and an ErrorInfo detail, which the error mapping reads.
func notFound(tb testing.TB) *connect.Error {
	tb.Helper()

	cerr := connect.NewError(connect.CodeNotFound, stderrors.New("no such thing"))
	detail, err := connect.NewErrorDetail(&errdetails.ErrorInfo{Reason: string(apperrors.CodeNotFound)})
	testza.AssertNil(tb, err)
	cerr.AddDetail(detail)

	return cerr
}

// handlerClient answers a request by calling the handler: no connection, so
// what is measured is the client and its interceptors.
type handlerClient struct{ handler http.Handler }

func (c handlerClient) Do(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)

	return rec.Result(), nil
}

// plainServer is a Connect handler with no interceptors. It leaves small
// responses uncompressed: gzip would dominate every number here.
func plainServer(fail *connect.Error) handlerClient {
	return handlerClient{handler: connect.NewUnaryHandler(
		benchProcedure,
		func(_ context.Context, req *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
			if fail != nil {
				return nil, fail
			}
			return connect.NewResponse(req.Msg), nil
		},
		connect.WithCompressMinBytes(benchCompressMinBytes),
	)}
}

func plainClient(server handlerClient) *echoClient {
	return connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](server, benchBaseURL+benchProcedure)
}

func benchModule(tb testing.TB, options ...Option) *Client {
	tb.Helper()

	return benchModuleIn(tb, benchContext(), options...)
}

// benchContext is a DI context with a test profile: a production one refuses
// a client without mTLS.
func benchContext() context.Context {
	ctx := lakta.NewContext(context.Background())
	lakta.ProvideValue(ctx, config.Profile("test"))

	return ctx
}

// benchModuleIn initializes the module against ctx, whose DI the slot
// constructors resolve their parameters from.
func benchModuleIn(tb testing.TB, ctx context.Context, options ...Option) *Client {
	tb.Helper()

	m := NewModule(append([]Option{func(c *Config) { c.BaseURL = benchBaseURL }}, options...)...)
	if err := lakta.InitModule(ctx, m); err != nil {
		tb.Fatal(err)
	}

	return m.Client()
}

// laktaClient is a client with the module's slot pipeline. It sends through
// server instead of the module's http.Client, which needs a listener.
func laktaClient(tb testing.TB, server handlerClient, options ...Option) *echoClient {
	tb.Helper()

	return through(server, benchModule(tb, options...))
}

func through(server handlerClient, client *Client) *echoClient {
	return connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](server, client.BaseURL()+benchProcedure, client.Options()...)
}

// unsampledClient is the default pipeline on a real SDK provider that records
// nothing, which the telemetry slot takes from DI.
func unsampledClient(tb testing.TB, server handlerClient) *echoClient {
	tb.Helper()

	ctx := benchContext()
	lakta.ProvideValue[oteltrace.TracerProvider](ctx, sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())))

	return through(server, benchModuleIn(tb, ctx))
}

// servedRequest is the context of a call made while serving a request: it
// carries the request's ID and the credentials the handler chose.
func servedRequest() context.Context {
	return WithToken(lakta.WithRequestID(context.Background(), benchRequestID), benchToken)
}

func benchEcho(b *testing.B, client *echoClient, wantFailure bool) {
	b.Helper()

	ctx := servedRequest()
	msg := wrapperspb.String("bench")

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if _, err := client.CallUnary(ctx, connect.NewRequest(msg)); (err != nil) != wantFailure {
			b.Fatalf("got %v, want failure: %v", err, wantFailure)
		}
	}
}

// BenchmarkUnary is one unary call into a plain Connect handler: connect's
// client alone, the module's pipeline as it comes, and the pipeline with one
// default slot emptied at a time.
func BenchmarkUnary(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchEcho(b, plainClient(plainServer(nil)), false) })
	b.Run("defaults", func(b *testing.B) { benchEcho(b, laktaClient(b, plainServer(nil)), false) })
	b.Run("defaults_otel_sdk_unsampled", func(b *testing.B) {
		benchEcho(b, unsampledClient(b, plainServer(nil)), false)
	})

	for _, slot := range defaultClientSlots() {
		b.Run("without_"+slot.String(), func(b *testing.B) {
			benchEcho(b, laktaClient(b, plainServer(nil), ReplaceSlot(slot)), false)
		})
	}
}

// BenchmarkUnaryNotFound is the failing call: the error mapping slot builds a
// DownstreamError from the Connect error and its details.
func BenchmarkUnaryNotFound(b *testing.B) {
	b.Run("bare", func(b *testing.B) { benchEcho(b, plainClient(plainServer(notFound(b))), true) })
	b.Run("defaults", func(b *testing.B) { benchEcho(b, laktaClient(b, plainServer(notFound(b))), true) })
	b.Run("without_error_mapping", func(b *testing.B) {
		benchEcho(b, laktaClient(b, plainServer(notFound(b)), ReplaceSlot(lakta.ClientSlotErrorMapping)), true)
	})
}

// slotCall is one default slot entry called directly, with no client around it.
type slotCall struct {
	name string
	run  func() error
}

const (
	callTelemetry       = "telemetry"
	callClientIP        = "client_ip"
	callRequestID       = "request_id"
	callRequestIDAbsent = "request_id_absent"
	callErrorMapping    = "error_mapping"
	callDeadline        = "deadline"
	callDeadlineOwn     = "deadline_caller_has_one"
	callCredentials     = "credentials"
)

// slotCalls returns the default interceptors, and the fixed client IP step,
// as direct calls that end in fail.
func slotCalls(tb testing.TB, fail error) []slotCall {
	tb.Helper()

	client := benchModule(tb)
	config := NewDefaultConfig()
	config.BaseURL = benchBaseURL

	// No otel module: the global providers, which record nothing.
	telemetry, err := newTelemetry(
		&config, lakta.Optional[oteltrace.TracerProvider]{}, lakta.Optional[otelmetric.MeterProvider]{}, lakta.Optional[propagation.TextMapPropagator]{},
	)
	testza.AssertNil(tb, err)

	resp := connect.NewResponse(wrapperspb.String("bench"))
	next := func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		if fail != nil {
			return nil, fail
		}
		return resp, nil
	}

	call := func(name string, ctx context.Context, interceptor connect.Interceptor) slotCall {
		unary := interceptor.WrapUnary(next)
		req := connect.NewRequest(wrapperspb.String("bench"))

		return slotCall{name: name, run: func() error {
			_, err := unary(ctx, req)
			return err
		}}
	}

	withDeadline, cancel := context.WithTimeout(servedRequest(), config.MaxDeadline/2)
	tb.Cleanup(cancel)

	return []slotCall{
		call(callTelemetry, servedRequest(), telemetry),
		call(callClientIP, servedRequest(), newClientIP()),
		call(callRequestID, servedRequest(), newRequestID()),
		call(callRequestIDAbsent, context.Background(), newRequestID()),
		call(callErrorMapping, servedRequest(), newErrorMapping()),
		call(callDeadline, servedRequest(), newDeadline(&config)),
		call(callDeadlineOwn, withDeadline, newDeadline(&config)),
		call(callCredentials, servedRequest(), newCredentials(client)),
	}
}

// BenchmarkSlot is each default interceptor on its own.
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

	for _, call := range slotCalls(b, notFound(b)) {
		if call.name != callErrorMapping {
			continue
		}

		b.Run(call.name+"_not_found", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if apperrors.DownstreamCode(call.run()) != apperrors.CodeNotFound {
					b.Fatal("the call must fail as a downstream NOT_FOUND")
				}
			}
		})
	}
}
