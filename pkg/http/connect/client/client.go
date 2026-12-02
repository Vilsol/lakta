package connectclient

import (
	"context"
	"crypto/tls"
	stderrors "errors"
	"net/http"

	"connectrpc.com/connect"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
	"golang.org/x/oauth2"
)

// Client is a configured outbound Connect client; pass HTTPClient, BaseURL
// and Options to a generated NewXxxClient constructor.
type Client struct {
	httpClient *http.Client
	baseURL    string
	tokens     oauth2.TokenSource
	options    []connect.ClientOption
}

// HTTPClient returns the HTTP/2 client (mTLS when a TLS provider is set).
func (c *Client) HTTPClient() connect.HTTPClient { return c.httpClient } //nolint:ireturn // generated clients take connect.HTTPClient

// BaseURL returns the downstream base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// Options returns the client options: the slot pipeline (see WithSlot), which
// by default carries OTel tracing and metrics, the request ID, error mapping,
// the deadline cap and the credentials.
func (c *Client) Options() []connect.ClientOption { return c.options }

// newClient builds the slot pipeline; slot constructors with DI parameters
// need the injector in ctx.
func newClient(ctx context.Context, tlsConfig *tls.Config, cfg *Config, tokens oauth2.TokenSource) (*Client, error) {
	transport := &http.Transport{TLSClientConfig: tlsConfig, ForceAttemptHTTP2: true}
	c := &Client{
		httpClient: &http.Client{Transport: transport},
		baseURL:    cfg.BaseURL,
		tokens:     tokens,
	}

	interceptors, err := cfg.chain(ctx, c)
	if err != nil {
		return nil, err
	}
	c.options = []connect.ClientOption{connect.WithInterceptors(interceptors...)}

	return c, nil
}

// downstreamError keeps the downstream connect error as the cause of an
// opaque error, so it is logged but never rendered to our caller.
type downstreamError struct{ cause *connect.Error }

func (e *downstreamError) Error() string { return "downstream call failed: " + e.cause.Error() }
func (e *downstreamError) Unwrap() error { return e.cause }

// DownstreamCode returns the code the downstream service answered with, or
// connect.CodeUnknown when err did not come from a downstream response.
func DownstreamCode(err error) connect.Code {
	var de *downstreamError
	if stderrors.As(err, &de) {
		return de.cause.Code()
	}
	return connect.CodeUnknown
}

// mapError turns a downstream failure into UNAVAILABLE (transient) or
// INTERNAL; the downstream code and message stay in the cause. An oops error
// that carries no Connect error was raised by a slot further in (credentials,
// application code), not by the downstream, and keeps the class it was given.
func mapError(err error) error {
	var cerr *connect.Error
	if !stderrors.As(err, &cerr) {
		if _, raisedHere := oops.AsOops(err); raisedHere {
			return err
		}
		return oops.Tags(apperrors.ClassUnavailable).Wrap(err)
	}

	class := apperrors.ClassInternal
	switch cerr.Code() { //nolint:exhaustive // everything else is not worth retrying
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeResourceExhausted, connect.CodeAborted:
		class = apperrors.ClassUnavailable
	}
	return oops.Code("DOWNSTREAM_FAILED").Tags(class).Wrap(&downstreamError{cause: cerr})
}
