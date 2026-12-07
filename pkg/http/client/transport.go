package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
)

const requestIDHeader = "X-Request-Id"

// resolveBaseURL sends a request whose URL has no host to base, the request's
// path appended to the base path. It is the outermost step, so every slot sees
// the URL the request is really sent to.
func resolveBaseURL(base *url.URL, next http.RoundTripper) http.RoundTripper {
	return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "" {
			return next.RoundTrip(req)
		}

		// JoinPath keeps a base without a path relative ("v1/x"), which is
		// not a request target a server accepts.
		rooted := *base
		if rooted.Path == "" {
			rooted.Path = "/"
		}

		resolved := rooted.JoinPath(req.URL.EscapedPath())
		resolved.RawQuery = req.URL.RawQuery

		out := req.Clone(req.Context())
		out.URL = resolved

		return next.RoundTrip(out)
	})
}

// forwardRequestID sends the ID of the request being served to the callee,
// unless the caller set the header itself.
func forwardRequestID(next http.RoundTripper) http.RoundTripper {
	return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		id := lakta.RequestID(req.Context())
		if id == "" || req.Header.Get(requestIDHeader) != "" {
			return next.RoundTrip(req)
		}

		out := req.Clone(req.Context())
		out.Header.Set(requestIDHeader, id)

		return next.RoundTrip(out)
	})
}

// capDeadline bounds a round trip, reading the response body included, to
// limit unless the caller's own deadline is sooner.
func capDeadline(limit time.Duration, next http.RoundTripper) http.RoundTripper {
	return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		ctx := req.Context()
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= limit {
			return next.RoundTrip(req)
		}

		ctx, cancel := context.WithTimeout(ctx, limit)

		resp, err := next.RoundTrip(req.WithContext(ctx))
		if err != nil {
			cancel()
			return nil, err //nolint:wrapcheck // the transport's error is the caller's to match
		}

		// Cancelling here would cut off the body the caller has yet to read.
		resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}

		return resp, nil
	})
}

type cancelOnClose struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close() //nolint:wrapcheck // the body's own error
}

// mapTransportFailure turns a round trip that got no response into an
// *apperrors.DownstreamError, as the RPC clients do for a failed call: the
// upstream was unreachable, or too slow for max_deadline. A response is never
// an error here, whatever its status.
func mapTransportFailure(next http.RoundTripper) http.RoundTripper {
	return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err == nil {
			return resp, nil
		}

		// Turned away by a slot further in (a circuit breaker, a credentials
		// failure): already said in this service's own words.
		if _, own := errors.AsType[*apperrors.AppError](err); own {
			return nil, err //nolint:wrapcheck // the slot's own error passes through unchanged
		}

		// The caller gave up or ran out of time; a deadline from max_deadline
		// leaves its context alive and is the upstream being too slow.
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return nil, fmt.Errorf("%w: %w", ctxErr, err)
		}

		code := apperrors.CodeUnavailable
		if errors.Is(err, context.DeadlineExceeded) {
			code = apperrors.CodeDeadlineExceeded
		}

		return nil, apperrors.Downstream(code, err)
	})
}
