package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	telemetryTransport = "http"

	attrRequestMethod  = "http.request.method"
	attrResponseStatus = "http.response.status_code"
	attrServerAddress  = "server.address"
	attrServerPort     = "server.port"
	attrURLFull        = "url.full"

	// methodOther stands for a method net/http does not name: the method is a
	// metric attribute, and a client that forwards its caller's must not let
	// the caller mint new ones.
	methodOther = "_OTHER"

	portHTTP  = 80
	portHTTPS = 443
)

type procedureKey struct{}

// WithProcedure names the requests sent with ctx for telemetry. A plain HTTP
// call has no route pattern and its path may hold an ID, so by default it is
// measured under its method alone; a name given here is used as
// lakta.procedure and as the span name instead. It must be one of a bounded
// set, a pattern and never the path itself:
//
//	ctx = httpclient.WithProcedure(ctx, "GET /invoices/:id")
//	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/invoices/"+id, nil)
func WithProcedure(ctx context.Context, procedure string) context.Context {
	return context.WithValue(ctx, procedureKey{}, procedure)
}

// newTelemetry is the built-in of the telemetry slot: a client span and the
// lakta client metric per request, and the trace context in the request
// headers. It is the outermost slot, so a request the resilience slot retries
// is one measurement, and it lasts until the response body is closed.
func newTelemetry(
	c *Config,
	tp lakta.Optional[trace.TracerProvider], mp lakta.Optional[metric.MeterProvider], propagator lakta.Optional[propagation.TextMapPropagator],
) (Middleware, error) {
	client, err := telemetry.NewClient(telemetry.ProvidersFrom(tp, mp, propagator), telemetryTransport, c.Name)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build http client telemetry")
	}

	return func(next http.RoundTripper) http.RoundTripper {
		return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			method := requestMethod(req.Method)
			procedure, named := req.Context().Value(procedureKey{}).(string)
			if !named {
				procedure = method
			}

			// The trace context goes into a copy: the request is the caller's.
			header := req.Header.Clone()
			if header == nil {
				header = http.Header{}
			}

			ctx, call := client.Start(req.Context(), procedure, procedure, propagation.HeaderCarrier(header))
			if span := trace.SpanFromContext(ctx); span.IsRecording() {
				span.SetAttributes(requestAttributes(method, req.URL)...)
			}

			out := req.WithContext(ctx)
			out.Header = header

			resp, err := next.RoundTrip(out)
			if err != nil {
				code := apperrors.DownstreamCode(err)
				if code == "" {
					code = apperrors.CodeOf(err)
				}
				call.End(code, err)

				return nil, err //nolint:wrapcheck // the pipeline's error is the caller's to match
			}

			if resp.Body == nil || resp.Body == http.NoBody {
				endResponse(call, resp.StatusCode)
				return resp, nil
			}
			// The call lasts until the caller has read the response.
			resp.Body = &measuredBody{ReadCloser: resp.Body, call: call, status: resp.StatusCode}

			return resp, nil
		})
	}, nil
}

func requestMethod(method string) string {
	switch method {
	case "":
		return http.MethodGet
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return methodOther
	}
}

// requestAttributes describes where the request goes. The URL is recorded
// without its query string and user: either may hold a secret.
func requestAttributes(method string, u *url.URL) []attribute.KeyValue {
	port := portHTTP
	if u.Scheme == "https" {
		port = portHTTPS
	}
	if p, err := strconv.Atoi(u.Port()); err == nil {
		port = p
	}

	return []attribute.KeyValue{
		attribute.String(attrRequestMethod, method),
		attribute.String(attrServerAddress, u.Hostname()),
		attribute.Int(attrServerPort, port),
		attribute.String(attrURLFull, (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()),
	}
}

// measuredBody ends the call when the response body is closed.
type measuredBody struct {
	io.ReadCloser

	call   *telemetry.Call
	status int
	ended  atomic.Bool
}

func (b *measuredBody) Close() error {
	err := b.ReadCloser.Close()
	if b.ended.CompareAndSwap(false, true) {
		endResponse(b.call, b.status)
	}

	return err //nolint:wrapcheck // the body's own error
}

// endResponse closes a call that was answered: the status decides its code.
func endResponse(call *telemetry.Call, status int) {
	call.End(apperrors.CodeFromHTTP(status), nil, attribute.Int(attrResponseStatus, status))
}
