package httpclient

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

const defaultMaxDeadline = 30 * time.Second

// Config represents configuration for the HTTP client [Module].
type Config struct {
	// Name is the instance name; one instance per upstream.
	Name string `koanf:"-"`

	// BaseURL is the upstream's base URL, e.g. https://api.example.com/v2. A
	// request whose URL has no host is sent there, its path appended to the
	// base path; a request with a host is sent as it is. Empty means every
	// request carries a full URL.
	BaseURL string `koanf:"base_url"`

	// MaxDeadline caps each attempt, reading the response body included: the
	// deadline is min(caller's remaining, MaxDeadline). Zero means no cap.
	MaxDeadline time.Duration `koanf:"max_deadline"`

	// Native sets the net/http Transport fields, by the snake_case name of the
	// field: the connection pool, transport timeouts and TLS settings. A key
	// left unset keeps the value of net/http's default transport.
	Native config.Native[http.Transport] `koanf:"native"`

	// Transport is what the pipeline sends requests through instead of the
	// module's own http.Transport. The native block does not reach it.
	Transport http.RoundTripper `code_only:"WithTransport" koanf:"-"`

	// Slots is the pipeline around the transport.
	Slots lakta.ClientSlots `code_only:"WithSlot" koanf:"-"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{Name: config.DefaultInstanceName, MaxDeadline: defaultMaxDeadline, Slots: defaultSlots()}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// Validate checks the base URL, and that no native key is set for a transport
// the module does not build.
func (c *Config) Validate() error {
	var problems []error

	if c.BaseURL != "" {
		if _, err := c.ParsedBaseURL(); err != nil {
			problems = append(problems, err)
		}
	}

	if c.Transport != nil && len(c.Native.Values()) > 0 {
		problems = append(problems, oops.Errorf("native is set, but the transport given through WithTransport is not built from it"))
	}

	return errors.Join(problems...)
}

// ParsedBaseURL returns BaseURL as a URL; it must name a scheme and a host.
func (c *Config) ParsedBaseURL() (*url.URL, error) {
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to parse base_url")
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, oops.Errorf("base_url %q must be an absolute http or https URL", c.BaseURL)
	}

	return base, nil
}

// HTTPTransport returns the http.Transport the configuration describes:
// net/http's default transport with the native block applied.
func (c *Config) HTTPTransport() *http.Transport {
	transport := &http.Transport{}
	if std, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = std.Clone()
	}
	c.Native.Apply(transport)

	return transport
}

// Option configures the Module.
type Option func(*Config)

// WithName sets the instance name.
func WithName(name string) Option { return func(c *Config) { c.Name = name } }

// WithTransport sends requests through rt instead of the module's own
// http.Transport: a transport from another library, or a test double.
func WithTransport(rt http.RoundTripper) Option { return func(c *Config) { c.Transport = rt } }
