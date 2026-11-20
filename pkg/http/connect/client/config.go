package connectclient

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

const (
	defaultMaxDeadline  = 30 * time.Second
	defaultTokenTimeout = 5 * time.Second
)

// Config represents configuration for the outbound client [Module].
type Config struct {
	// Name is the instance name; one instance per downstream service.
	Name string `koanf:"-"`

	// BaseURL of the downstream service, e.g. https://dbsvc.errs.svc:8080.
	BaseURL string `koanf:"base_url" required:"true"`

	// MaxDeadline caps every call: the deadline is min(inbound remaining,
	// MaxDeadline). Zero means no cap.
	MaxDeadline time.Duration `koanf:"max_deadline"`

	// TokenURL, ClientID and ClientSecretFile configure AsService
	// (OAuth2 client credentials). The secret is read from the file at Init.
	// ClientID and ClientSecretFile are required once TokenURL is set.
	TokenURL         string   `koanf:"token_url"`
	ClientID         string   `koanf:"client_id"`
	ClientSecretFile string   `koanf:"client_secret_file"`
	Scopes           []string `koanf:"scopes"`

	// TokenTimeout bounds each token endpoint request. Zero means no limit.
	TokenTimeout time.Duration `koanf:"token_timeout"`

	// TLSProvider builds the client TLS config during Init (e.g. spiffe.ClientTLS(serverID)).
	TLSProvider func(ctx context.Context) (*tls.Config, error) `code_only:"WithTLSProvider" koanf:"-"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{Name: config.DefaultInstanceName, MaxDeadline: defaultMaxDeadline, TokenTimeout: defaultTokenTimeout}
}

// Validate checks the rules that span fields: a TLS provider needs an https
// base URL, and client credentials need all their parts.
func (c *Config) Validate() error {
	var problems []error

	if c.TLSProvider != nil && c.BaseURL != "" && !strings.HasPrefix(c.BaseURL, "https://") {
		problems = append(problems, oops.Errorf("base_url %q must use https when a TLS provider is set", c.BaseURL))
	}

	if c.TokenURL != "" {
		if c.ClientID == "" {
			problems = append(problems, oops.Errorf("client_id is required when token_url is set"))
		}
		if c.ClientSecretFile == "" {
			problems = append(problems, oops.Errorf("client_secret_file is required when token_url is set"))
		}
	}

	return errors.Join(problems...)
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// Option configures the Module.
type Option func(*Config)

// WithName sets the instance name.
func WithName(name string) Option { return func(c *Config) { c.Name = name } }

// WithTLSProvider sets the client TLS config builder.
func WithTLSProvider(fn func(ctx context.Context) (*tls.Config, error)) Option {
	return func(c *Config) { c.TLSProvider = fn }
}

// WithClientCredentials configures AsService.
func WithClientCredentials(tokenURL, clientID, secretFile string, scopes ...string) Option {
	return func(c *Config) {
		c.TokenURL, c.ClientID, c.ClientSecretFile, c.Scopes = tokenURL, clientID, secretFile, scopes
	}
}
