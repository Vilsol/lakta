package temporal

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	defaultTarget = "localhost:7233"
)

// Registrar is the plain registrar signature. WithRegistrar also accepts
// functions that take DI dependencies after the worker.
type Registrar func(ctx context.Context, worker worker.Worker) error

// Config holds Temporal client and worker connection settings.
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Target specifies the Temporal server's target address for client connections.
	Target string `koanf:"target"`

	// TaskQueue specifies the Temporal task queue name for workflow and activity execution.
	TaskQueue string `koanf:"task_queue" required:"true"`

	// Namespace defines the Temporal namespace to be used for client and worker operations.
	Namespace string `koanf:"namespace"`

	// Insecure indicates whether transport credentials should be bypassed, enabling an insecure connection.
	Insecure bool `koanf:"insecure"`

	// Credentials specifies the TransportCredentials for secure communication with Temporal services.
	Credentials credentials.TransportCredentials `code_only:"true" koanf:"-"`

	// Registrars holds the functions registering workflows and activities on a
	// Temporal worker, called in order with their dependencies resolved from DI.
	Registrars []lakta.Constructor `code_only:"WithRegistrar" koanf:"-"`

	// Enabled turns the worker on. When false no worker runs and Start just
	// waits for shutdown; the lazy client is still registered so dependents
	// start, and it connects only if something uses it. Default true.
	Enabled bool `koanf:"enabled"`

	healthInterval time.Duration
	backoff        time.Duration
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		Target:     defaultTarget,
		Registrars: make([]lakta.Constructor, 0),
		Namespace:  "default",
		Enabled:    true,

		healthInterval: defaultHealthInterval,
		backoff:        defaultBackoff,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// LoadFromKoanf loads configuration from koanf instance at the given path.
func (c *Config) LoadFromKoanf(k *koanf.Koanf, path string) error {
	return oops.Wrapf(config.UnmarshalKoanf(c, k, path), "failed to unmarshal config")
}

// GetCredentials returns the transport credentials, applying Insecure if set.
func (c *Config) GetCredentials() credentials.TransportCredentials { //nolint:ireturn
	if c.Credentials != nil {
		return c.Credentials
	}
	if c.Insecure {
		return insecure.NewCredentials()
	}
	return nil
}

// DialOptions returns grpc.DialOption slice for the temporal client connection.
func (c *Config) DialOptions() []grpc.DialOption {
	opts := []grpc.DialOption{
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	}
	if creds := c.GetCredentials(); creds != nil {
		opts = append(opts, grpc.WithTransportCredentials(creds))
	}
	return opts
}

// ClientOptions returns temporal client.Options with config values applied.
func (c *Config) ClientOptions(logger log.Logger, interceptors []interceptor.ClientInterceptor) client.Options {
	return client.Options{
		HostPort:     c.Target,
		Namespace:    c.Namespace,
		Logger:       logger,
		Interceptors: interceptors,
		ConnectionOptions: client.ConnectionOptions{
			DialOptions: c.DialOptions(),
		},
	}
}

// WorkerOptions returns temporal worker.Options with config values applied.
func (c *Config) WorkerOptions(ctx context.Context, interceptors []interceptor.WorkerInterceptor) worker.Options {
	return worker.Options{
		BackgroundActivityContext: ctx,
		Interceptors:              interceptors,
	}
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithTarget sets the target address for the Temporal server.
func WithTarget(target string) Option {
	return func(m *Config) { m.Target = target }
}

// WithTaskQueue sets the Temporal task queue name.
func WithTaskQueue(queue string) Option {
	return func(m *Config) { m.TaskQueue = queue }
}

// WithNamespace sets the Temporal namespace.
func WithNamespace(namespace string) Option {
	return func(m *Config) { m.Namespace = namespace }
}

// WithInsecure enables or disables insecure transport credentials.
func WithInsecure(insecure bool) Option {
	return func(m *Config) { m.Insecure = insecure }
}

// WithEnabled turns the worker on or off; the lazy client is registered either way.
func WithEnabled(enabled bool) Option {
	return func(m *Config) { m.Enabled = enabled }
}

func withHealthInterval(d time.Duration) Option {
	return func(m *Config) { m.healthInterval = d }
}

func withBackoff(d time.Duration) Option {
	return func(m *Config) { m.backoff = d }
}

// WithRegistrar adds a workflow/activity registrar (code-only). registrar is a
// function taking the worker.Worker, optionally a context.Context, and any
// number of dependencies resolved from DI; it may return an error:
//
//	temporal.WithRegistrar(func(w worker.Worker, a *Activities) { w.RegisterActivity(a) })
//
// It panics if registrar is not such a function.
func WithRegistrar(registrar any) Option {
	c := lakta.NewConstructor(registrar, reflect.TypeFor[worker.Worker]())
	if len(c.Provides()) > 0 {
		panic(fmt.Sprintf("temporal: registrar %s must return nothing or an error, got %T", c.Name(), registrar))
	}

	return func(m *Config) { m.Registrars = append(m.Registrars, c) }
}
