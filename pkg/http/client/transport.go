package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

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

		resolved := base.JoinPath(req.URL.EscapedPath())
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
