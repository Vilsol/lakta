package connectclient

import (
	"context"
	"crypto/tls"
	"net/http"

	"connectrpc.com/connect"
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
