package actuator

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
)

const defaultPort = 6060

// ShowValues enum values for the show_values config key.
const (
	ShowNever          = "never"
	ShowAlways         = "always"
	ShowWhenAuthorized = "when_authorized"
)

// Endpoint sub-paths (relative to BasePath). Sensitive ones require auth.
const (
	epModules   = "/modules"
	epStartup   = "/startup"
	epConfig    = "/config"
	epRoutes    = "/routes"
	epInfo      = "/info"
	epHealth    = "/health"
	epDI        = "/di"
	epGoroutine = "/goroutine"
	epVars      = "/vars"
	epLoggers   = "/loggers"
	epPprof     = "/pprof"
)

// EndpointToggles gates the optional endpoint groups. UI is kept as a config
// flag but has no handler this phase (dashboard deferred).
type EndpointToggles struct {
	Pprof   bool `koanf:"pprof"`
	Expvar  bool `koanf:"expvar"`
	UI      bool `koanf:"ui"`
	Loggers bool `koanf:"loggers"`
}

// Config represents configuration for the actuator [Module]. Defaults are
// security-conservative: disabled, loopback-bound, values masked.
type Config struct {
	// Name is the instance name.
	Name string `koanf:"-"`

	// Enabled gates the whole module; when false the runtime skips it.
	Enabled bool `koanf:"enabled"`

	// Host to bind the private actuator listener. Unused with WithMount.
	Host string `koanf:"host"`

	// Port to bind.
	Port uint16 `koanf:"port"`

	// BasePath prefixes every endpoint.
	BasePath string `koanf:"base_path"`

	// ShowValues controls config-value masking: never renders matched leaves
	// as ******, always shows them, when_authorized shows them only to callers
	// that pass Auth. Endpoints that do not require auth still answer everyone
	// else, with values masked; without Auth nobody passes, so when_authorized
	// masks like never.
	ShowValues string `enum:"never,always,when_authorized" koanf:"show_values" required:"true"`

	// RedactPatterns are regular expressions that extend (do not replace) the
	// default key-redaction set.
	RedactPatterns []string `koanf:"redact_patterns"`

	// Endpoints toggles optional endpoint groups.
	Endpoints EndpointToggles `koanf:"endpoints"`

	// AllowInsecure lets the module start on a non-loopback Host without Auth,
	// with a warning. Sensitive endpoints still reject every request.
	AllowInsecure bool `koanf:"allow_insecure"`

	// Mount, when set, mounts endpoints under the caller's router instead of a
	// private listener (escape hatch, code-only).
	Mount fiber.Router `code_only:"WithMount" koanf:"-"`

	// Auth is caller-supplied middleware gating sensitive (and optionally all)
	// endpoints (code-only). The real JWT verifier is a later phase.
	Auth fiber.Handler `code_only:"WithAuth" koanf:"-"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		Enabled:    false,
		Host:       "127.0.0.1",
		Port:       defaultPort,
		BasePath:   "/debug",
		ShowValues: ShowNever,
		Endpoints:  EndpointToggles{Pprof: true, Expvar: true, UI: true, Loggers: true},
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config { return config.Apply(NewDefaultConfig(), options...) }

// Validate checks the redaction patterns, the listen address of the private
// listener, and the fail-closed rule that a non-loopback Host needs Auth
// unless AllowInsecure is set.
func (c *Config) Validate() error {
	var problems []error

	if _, err := c.SecretRedactor(); err != nil {
		problems = append(problems, err)
	}

	if c.Mount == nil {
		if _, err := c.addrPort(); err != nil {
			problems = append(problems, err)
		}
	}

	if c.Auth == nil && !c.AllowInsecure && !c.isLoopback() {
		problems = append(problems, oops.Errorf("host %q is not loopback and no auth is configured: provide WithAuth or set allow_insecure=true", c.Host))
	}

	return errors.Join(problems...)
}

// SecretRedactor compiles the default key patterns plus RedactPatterns into a
// ready Redactor honoring ShowValues.
func (c *Config) SecretRedactor() (*Redactor, error) {
	return NewRedactor(c.RedactPatterns, c.ShowValues)
}

// RequiresAuth reports whether the endpoint (BasePath-relative, e.g.
// "/goroutine") requires auth on any bind. True for goroutine/pprof/vars/loggers.
func (c *Config) RequiresAuth(endpoint string) bool {
	switch {
	case endpoint == epGoroutine, endpoint == epVars, endpoint == epLoggers:
		return true
	case strings.HasPrefix(endpoint, epPprof):
		return true
	default:
		return false
	}
}

// isLoopback reports whether Host resolves to a loopback address (security gate).
func (c *Config) isLoopback() bool {
	if strings.EqualFold(c.Host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(c.Host)
	if err != nil {
		return false
	}
	return addr.IsLoopback()
}

// addrPort parses the configured Host:Port into a netip.AddrPort.
func (c *Config) addrPort() (netip.AddrPort, error) {
	addr, err := netip.ParseAddr(c.Host)
	if err != nil {
		return netip.AddrPort{}, oops.Wrapf(err, "failed to parse host address %q", c.Host)
	}
	return netip.AddrPortFrom(addr, c.Port), nil
}

// Option manipulates Config.
type Option func(m *Config)

// WithName sets the instance name.
func WithName(name string) Option { return func(m *Config) { m.Name = name } }

// WithMount mounts endpoints under the caller's router instead of a private
// listener (code-only escape hatch).
func WithMount(router fiber.Router) Option { return func(m *Config) { m.Mount = router } }

// WithAuth sets the auth middleware gating sensitive endpoints (code-only).
func WithAuth(h fiber.Handler) Option { return func(m *Config) { m.Auth = h } }
