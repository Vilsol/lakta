// Package widget is a test fixture shaped like a lakta module's config
// package: every kind of nesting reflectcfg documents, plus code-only options.
package widget

import (
	"io/fs"
	"net/http"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/shared"
)

// Config configures the widget module.
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Host is the bind address.
	Host string `koanf:"host" native:"Host"`

	// Port is the listen port.
	Port uint16 `koanf:"port" required:"true"`

	// Debug turns verbose logging on.
	Debug bool `koanf:"debug"`

	// Timeout bounds each request.
	Timeout time.Duration `koanf:"timeout"`

	// Level selects the log level.
	Level string `enum:"debug,info" koanf:"level" reload:"true"`

	// Token authenticates against upstreams.
	Token string `koanf:"token" secret:"true"`

	// Tags label every emitted metric.
	Tags []string `koanf:"tags"`

	// TLS configures transport security.
	TLS shared.TLS `koanf:"tls"`

	// Retry is the optional retry policy.
	Retry *Retry `koanf:"retry" reload:"true"`

	// Caches declares named caches.
	Caches map[string]Cache `koanf:"caches" reload:"true"`

	// Upstreams lists the servers to proxy to.
	Upstreams []Upstream `koanf:"upstreams" required:"true"`

	// Native sets the shared.Engine fields this Config has no key for.
	Native config.Native[shared.Engine] `koanf:"native"`

	// Hooks run after start.
	Hooks []func() `code_only:"WithHook" koanf:"-"`

	// Transport has no WithTransport option: the tag must not be documented.
	Transport http.RoundTripper `code_only:"true" koanf:"-"`

	// Removed names an option that was deleted from this package.
	Removed string `code_only:"WithRemoved" koanf:"-"`

	migrations fs.FS `code_only:"WithMigrations" koanf:"-"`
}

// Retry configures retries of failed requests.
type Retry struct {
	// Attempts is the number of tries.
	Attempts int `koanf:"attempts" required:"true"`

	// Backoff is the pause between tries.
	Backoff time.Duration `koanf:"backoff"`
}

// Cache configures one named cache.
type Cache struct {
	// MaxSize bounds the entry count.
	MaxSize int `koanf:"max_size"`

	// TTL expires entries after a write.
	TTL time.Duration `koanf:"ttl"`
}

// Upstream is one server to proxy to.
type Upstream struct {
	// URL is the server address.
	URL string `koanf:"url" required:"true"`

	// Weight is the share of traffic.
	Weight int `koanf:"weight"`

	// TLS overrides transport security for this server.
	TLS *shared.TLS `koanf:"tls"`
}

// Limits is app config bound outside the modules tree, as config.Bind does.
type Limits struct {
	// MaxItems caps the page size.
	MaxItems int `koanf:"max_items"`

	// Burst is the optional burst policy.
	Burst *Retry `koanf:"burst"`
}

// Option configures the widget module.
type Option func(*Config)

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:      "default",
		Host:      "0.0.0.0",
		Port:      8080,
		Level:     "info",
		Tags:      []string{"a", "b"},
		Upstreams: []Upstream{{URL: "http://localhost:9000", Weight: 1}},
		Native:    config.NewNative(shared.Engine{Workers: 4, Pool: &shared.EnginePool{Warm: true}}),
	}
}

// WithHook adds a hook that runs after start.
func WithHook(hook func()) Option {
	return func(c *Config) { c.Hooks = append(c.Hooks, hook) }
}

// WithMigrations sets the embedded migration files and the directory holding them.
func WithMigrations(fsys fs.FS, dir string) Option {
	return func(c *Config) { c.migrations, _ = fs.Sub(fsys, dir) }
}
