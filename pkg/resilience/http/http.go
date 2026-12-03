// Package reshttp adapts named resilience policies to plain HTTP clients.
// NewClient returns a constructor for the HTTP client module's resilience slot:
//
//	httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient("upstream"))
//
// An unknown policy name fails the module's Init.
package reshttp

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/failsafe-go/failsafe-go"
	fspolicy "github.com/failsafe-go/failsafe-go/policy"
	"github.com/samber/oops"
)

// drainLimit is how much of a discarded response is read before it is closed:
// a connection whose response was read to the end goes back to the pool.
const drainLimit = 4 << 10

type options struct {
	registry *policy.Registry
}

// Option configures a constructor.
type Option func(*options)

// WithRegistry uses reg instead of the *policy.Registry from DI.
func WithRegistry(reg *policy.Registry) Option {
	return func(o *options) { o.registry = reg }
}

// NewClient returns a constructor for httpclient.WithSlot, meant for
// lakta.ClientSlotResilience: the middleware it builds runs each round trip
// through the named policy. That slot is outside the client's deadline and auth
// slots, which therefore apply to each attempt. Its *policy.Registry parameter
// makes the client module depend on the policy module, wherever the two are
// listed; with WithRegistry the constructor takes no parameters.
//
// The policy sees a failure when the transport returns an error, and when the
// upstream answers 429 or 5xx other than 501. A retry policy then sends the
// request again, whatever its method, so use one only for calls that are safe
// to repeat. The request body is sent anew on each attempt: from GetBody when
// the request has one, as requests built by net/http from a buffer or a string
// do, and otherwise from a copy read into memory.
//
// When the policy gives up on a failed response, the caller gets that last
// response, as it would without the policy. A rejection by the policy itself
// (an open circuit breaker, an exceeded rate limit or timeout) reaches the
// caller as the AppError policy.Rejection gives it, inside the *url.Error
// that http.Client returns; a transport failure is returned as it is.
func NewClient(policyName string, opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registry != nil {
		return func() (func(http.RoundTripper) http.RoundTripper, error) { return middleware(o.registry, policyName) }
	}

	return func(reg *policy.Registry) (func(http.RoundTripper) http.RoundTripper, error) {
		return middleware(reg, policyName)
	}
}

func middleware(reg *policy.Registry, policyName string) (func(http.RoundTripper) http.RoundTripper, error) {
	ex, err := reg.Executor(policyName)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to resolve resilience policy")
	}

	return func(next http.RoundTripper) http.RoundTripper { return &roundTripper{next: next, executor: ex} }, nil
}

type roundTripper struct {
	next     http.RoundTripper
	executor failsafe.Executor[any]
}

func (rt *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := replayableBody(req)
	if err != nil {
		return nil, err
	}

	var failed failedResponse

	result, err := rt.executor.WithContext(req.Context()).GetWithExecution(func(exec failsafe.Execution[any]) (any, error) {
		failed.discard()

		attempt := req.Clone(exec.Context())

		var err error
		if attempt.Body, err = body(); err != nil {
			return nil, oops.Wrapf(err, "failed to rewind the request body")
		}

		resp, err := rt.next.RoundTrip(attempt)
		if err != nil {
			return nil, err //nolint:wrapcheck // the transport's error is the caller's to match
		}

		// A policy with a timeout cancels the attempt's context as soon as the
		// attempt returns, while the caller has yet to read the body.
		if internal, ok := exec.(fspolicy.ExecutionInternal[any]); ok {
			resp.Body = &releaseOnClose{ReadCloser: resp.Body, release: internal.DeferCancel()}
		}

		if !isFailure(resp.StatusCode) {
			return resp, nil
		}

		failed.keep(resp)

		return nil, &statusError{status: resp.Status}
	})

	last := failed.take()
	if err == nil {
		discard(last)
		resp, _ := result.(*http.Response)

		return resp, nil
	}

	var status *statusError
	if last != nil && errors.As(err, &status) {
		return last, nil
	}

	discard(last)

	if rejected, ok := policy.Rejection(err); ok {
		return nil, rejected
	}

	return nil, err //nolint:wrapcheck // the transport's error is the caller's to match
}

// replayableBody returns a function yielding the request body from its start,
// once per attempt.
func replayableBody(req *http.Request) (func() (io.ReadCloser, error), error) {
	if req.Body == nil || req.Body == http.NoBody {
		return func() (io.ReadCloser, error) { return req.Body, nil }, nil //nolint:unparam // the shape of http.Request.GetBody
	}

	// Every attempt gets a body of its own, so the caller's is done with here.
	defer func() { _ = req.Body.Close() }()

	if req.GetBody != nil {
		return req.GetBody, nil
	}

	buf, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to read the request body")
	}

	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf)), nil }, nil //nolint:unparam // the shape of http.Request.GetBody
}

// isFailure reports whether a status is one the upstream may answer differently next time.
func isFailure(status int) bool {
	return status == http.StatusTooManyRequests || (status >= http.StatusInternalServerError && status != http.StatusNotImplemented)
}

// statusError is how a failed response is shown to the policy, which only
// counts errors as failures.
type statusError struct{ status string }

func (e *statusError) Error() string { return "upstream answered " + e.status }

// failedResponse holds the latest failed response: it is the caller's result
// if the policy gives up, and is discarded once another attempt starts.
type failedResponse struct {
	mu    sync.Mutex
	resp  *http.Response
	taken bool
}

func (f *failedResponse) keep(resp *http.Response) {
	f.mu.Lock()
	stale := f.resp
	// A hedged attempt can end after the round trip has returned.
	if f.taken {
		stale = resp
	} else {
		f.resp = resp
	}
	f.mu.Unlock()

	discard(stale)
}

func (f *failedResponse) discard() {
	f.mu.Lock()
	previous := f.resp
	f.resp = nil
	f.mu.Unlock()

	discard(previous)
}

func (f *failedResponse) take() *http.Response {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.taken = true
	resp := f.resp
	f.resp = nil

	return resp
}

func discard(resp *http.Response) {
	if resp == nil {
		return
	}

	_, _ = io.CopyN(io.Discard, resp.Body, drainLimit)
	_ = resp.Body.Close()
}

type releaseOnClose struct {
	io.ReadCloser

	release func()
}

func (b *releaseOnClose) Close() error {
	defer b.release()
	return b.ReadCloser.Close() //nolint:wrapcheck // the body's own error
}
