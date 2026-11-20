package connectclient

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// Module provides a *Client at modules.http.connect_client.<instance>.
type Module struct {
	lakta.NamedBase

	config Config
	client *Client
}

// NewModule creates an outbound client module.
func NewModule(options ...Option) *Module {
	cfg := NewConfig(options...)
	return &Module{NamedBase: lakta.NewNamedBase(cfg.Name), config: cfg}
}

// ConfigPath returns modules.http.connect_client.<name>.
func (m *Module) ConfigPath() string {
	return config.ModulePath(config.CategoryHTTP, "connect_client", m.config.Name)
}

// LoadConfig loads configuration from koanf.
func (m *Module) LoadConfig(k *koanf.Koanf) error { return m.config.LoadFromKoanf(k, m.ConfigPath()) }

// Client returns the configured client (nil before Init).
func (m *Module) Client() *Client { return m.client }

// Init builds the TLS config and the client-credentials token source.
func (m *Module) Init(ctx context.Context) error {
	if m.config.BaseURL == "" {
		return oops.Errorf("connectclient: base_url is required")
	}
	https := strings.HasPrefix(m.config.BaseURL, "https://")
	if m.config.TLSProvider != nil && !https {
		return oops.Errorf("connectclient: base_url %q must use https when a TLS provider is set", m.config.BaseURL)
	}
	if profile := activeProfile(ctx); profile.IsProduction() && (m.config.TLSProvider == nil || !https) {
		return oops.Errorf("connectclient: mTLS (TLS provider and https base_url) is required under production profile %q", profile)
	}

	var tlsConfig *tls.Config
	if m.config.TLSProvider != nil {
		var err error
		if tlsConfig, err = m.config.TLSProvider(ctx); err != nil {
			return oops.Wrapf(err, "connectclient: build TLS config")
		}
	}

	var tokens oauth2.TokenSource
	if m.config.TokenURL != "" {
		secret, err := os.ReadFile(m.config.ClientSecretFile)
		if err != nil {
			return oops.Wrapf(err, "connectclient: read client secret file")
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
	lakta.ProvideValue(ctx, m.client)

	return nil
}

// DescribeConfig returns the config loaded from k without changing the module.
func (m *Module) DescribeConfig(k *koanf.Koanf) (any, error) {
	cfg := m.config
	err := cfg.LoadFromKoanf(k, m.ConfigPath())
	return cfg, err
}

func activeProfile(ctx context.Context) config.Profile {
	if p, err := lakta.Invoke[config.Profile](ctx); err == nil {
		return p
	}
	return config.Profile(os.Getenv("LAKTA_PROFILE"))
}

// Provides declares the types this module registers in DI during Init.
func (m *Module) Provides() []reflect.Type {
	return []reflect.Type{reflect.TypeFor[*Client]()}
}

// Dependencies declares the optional types this module reads before Init.
func (m *Module) Dependencies() ([]reflect.Type, []reflect.Type) {
	return nil, []reflect.Type{reflect.TypeFor[*koanf.Koanf](), reflect.TypeFor[config.Profile]()}
}

// Shutdown closes idle connections.
func (m *Module) Shutdown(_ context.Context) error {
	if m.client != nil {
		m.client.httpClient.CloseIdleConnections()
	}
	return nil
}
