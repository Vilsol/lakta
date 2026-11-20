package connectclient

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// Module provides a *Client at modules.http.connect_client.<instance>.
type Module struct {
	config.Base[Config]

	config Config
	client *Client
}

// NewModule creates an outbound client module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "connect_client", m.config.Name, &m.config)

	return m
}

// Client returns the configured client (nil before Init).
func (m *Module) Client() *Client { return m.client }

// Init builds the TLS config and the client-credentials token source, and
// provides the *Client.
func (m *Module) Init(ctx context.Context, profile lakta.Optional[config.Profile]) (*Client, error) {
	if m.config.BaseURL == "" {
		return nil, oops.Errorf("connectclient: base_url is required")
	}
	https := strings.HasPrefix(m.config.BaseURL, "https://")
	if m.config.TLSProvider != nil && !https {
		return nil, oops.Errorf("connectclient: base_url %q must use https when a TLS provider is set", m.config.BaseURL)
	}
	if active := activeProfile(profile); active.IsProduction() && (m.config.TLSProvider == nil || !https) {
		return nil, oops.Errorf("connectclient: mTLS (TLS provider and https base_url) is required under production profile %q", active)
	}

	var tlsConfig *tls.Config
	if m.config.TLSProvider != nil {
		var err error
		if tlsConfig, err = m.config.TLSProvider(ctx); err != nil {
			return nil, oops.Wrapf(err, "connectclient: build TLS config")
		}
	}

	var tokens oauth2.TokenSource
	if m.config.TokenURL != "" {
		secret, err := os.ReadFile(m.config.ClientSecretFile)
		if err != nil {
			return nil, oops.Wrapf(err, "connectclient: read client secret file")
		}
		cc := clientcredentials.Config{
			ClientID:     m.config.ClientID,
			ClientSecret: strings.TrimSpace(string(secret)),
			TokenURL:     m.config.TokenURL,
			Scopes:       m.config.Scopes,
		}
		tokenCtx := context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, &http.Client{Timeout: m.config.TokenTimeout})
		tokens = cc.TokenSource(tokenCtx)
	}

	m.client = newClient(tlsConfig, m.config, tokens)

	return m.client, nil
}

func activeProfile(profile lakta.Optional[config.Profile]) config.Profile {
	if p, ok := profile.Get(); ok {
		return p
	}
	return config.Profile(os.Getenv("LAKTA_PROFILE"))
}

// Shutdown closes idle connections.
func (m *Module) Shutdown(_ context.Context) error {
	if m.client != nil {
		m.client.httpClient.CloseIdleConnections()
	}
	return nil
}
