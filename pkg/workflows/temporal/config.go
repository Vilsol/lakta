package temporal

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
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

// Registrar is the plain registrar signature. WithRegistrar also accepts
// functions that take DI dependencies after the worker.
type Registrar func(ctx context.Context, worker worker.Worker) error

// Config holds Temporal client and worker connection settings.
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Target specifies the Temporal server's target address for client connections.
	Target string `koanf:"target" native:"client.HostPort"`

	// TaskQueue specifies the Temporal task queue name for workflow and activity
	// execution. Needed only while the worker is enabled.
	TaskQueue string `koanf:"task_queue"`

	// Namespace defines the Temporal namespace to be used for client and worker operations.
	Namespace string `koanf:"namespace" native:"client.Namespace"`

	// Insecure indicates whether transport credentials should be bypassed, enabling an insecure connection.
	Insecure bool `koanf:"insecure"`

	// Credentials specifies the TransportCredentials for secure communication with Temporal services.
	Credentials credentials.TransportCredentials `code_only:"true" koanf:"-"`

	// Registrars holds the functions registering workflows and activities on a
	// Temporal worker, called in order with their dependencies resolved from DI.
	Registrars []lakta.Constructor `code_only:"WithRegistrar" koanf:"-"`

	// Slots is the pipeline every activity runs through: the built-in defaults
	// plus whatever WithSlot and ReplaceSlot put there. Workflows do not run
	// through it.
	Slots lakta.Slots `code_only:"WithSlot" koanf:"-"`

	// WorkerInterceptors are native Temporal worker interceptors, installed in
	// the order given inside the activity pipeline.
	WorkerInterceptors []lakta.Constructor `code_only:"WithWorkerInterceptor" koanf:"-"`

	// ClientInterceptors are native Temporal client interceptors, installed in
	// the order given inside the tracing interceptor.
	ClientInterceptors []lakta.Constructor `code_only:"WithClientInterceptor" koanf:"-"`

	// Enabled turns the worker on. When false no worker runs and Start just
	// waits for shutdown; the lazy client is still registered so dependents
	// start, and it connects only if something uses it.
	Enabled bool `koanf:"enabled"`

	// Native sets the Temporal SDK settings this Config has no key of its own for.
	Native NativeConfig `koanf:"native"`

	healthInterval time.Duration
	backoff        time.Duration
}

// NativeConfig holds one native block per Temporal SDK struct the module builds.
type NativeConfig struct {
	// Client sets the client.Options fields Config has no key of its own for,
	// by the snake_case name of the field. A key left unset keeps the SDK's
	// default.
	Client config.Native[client.Options] `koanf:"client" type:"client.Options"`

	// Worker sets the worker.Options fields Config has no key of its own for,
	// by the snake_case name of the field. A key left unset keeps the SDK's
	// default.
	Worker config.Native[worker.Options] `koanf:"worker" type:"worker.Options"`
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name:       config.DefaultInstanceName,
		Target:     "localhost:7233",
		Registrars: make([]lakta.Constructor, 0),
		Slots:      defaultSlots(),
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

// Validate checks the rules tags cannot express.
func (c *Config) Validate() error {
	if c.Enabled && c.TaskQueue == "" {
		return oops.Errorf("task_queue is required while the worker is enabled")
	}

	// Both describe the connection's transport security; with both set, which
	// one the SDK ends up using is not something a reader of the config can tell.
	if (c.Insecure || c.Credentials != nil) && nativeSets(c.Native.Client.Values(), "connection_options", "tls") {
		return oops.Errorf("insecure (or code-set credentials) and native.client.connection_options.tls both configure TLS: set only one")
	}

	return nil
}

// nativeSets reports whether the native values set anything at or under path,
// whether they arrive nested or as dotted keys.
func nativeSets(values map[string]any, path ...string) bool {
	dotted := strings.Join(path, ".")
	for key := range values {
		if key == dotted || strings.HasPrefix(key, dotted+".") {
			return true
		}
	}

	var current any = values
	for _, segment := range path {
		next, ok := current.(map[string]any)
		if !ok {
			return false
		}
		if current, ok = next[segment]; !ok {
			return false
		}
	}

	return true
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

// ClientOptions returns temporal client.Options: the native client block with
// this Config's own values applied on top.
func (c *Config) ClientOptions(logger log.Logger, interceptors []interceptor.ClientInterceptor) client.Options {
	var opts client.Options
	c.Native.Client.Apply(&opts)

	opts.HostPort = c.Target
	opts.Namespace = c.Namespace
	opts.Logger = logger
	opts.Interceptors = interceptors
	opts.ContextPropagators = append(opts.ContextPropagators, requestIDPropagator{})
	opts.ConnectionOptions.DialOptions = c.DialOptions()

	return opts
}

// WorkerOptions returns temporal worker.Options: the native worker block with
// this Config's own values applied on top.
func (c *Config) WorkerOptions(ctx context.Context, interceptors []interceptor.WorkerInterceptor) worker.Options {
	var opts worker.Options
	c.Native.Worker.Apply(&opts)

	opts.BackgroundActivityContext = ctx
	opts.Interceptors = interceptors

	return opts
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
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

// WithWorkerInterceptor adds a native Temporal worker interceptor (code-only).
// v is an interceptor.WorkerInterceptor or a constructor of one, whose
// parameters are resolved from DI at Init. Interceptors run in the order given,
// inside the activity pipeline. This is the way to intercept workflows, which
// the pipeline (WithSlot) leaves alone.
//
// It panics if v is neither.
func WithWorkerInterceptor(v any) Option {
	constructor := lakta.ConstructorFor[interceptor.WorkerInterceptor]("temporal.WithWorkerInterceptor", v)
	return func(m *Config) { m.WorkerInterceptors = append(m.WorkerInterceptors, constructor) }
}

// WithClientInterceptor adds a native Temporal client interceptor (code-only).
// v is an interceptor.ClientInterceptor or a constructor of one, whose
// parameters are resolved from DI at Init. Interceptors run in the order given,
// inside the tracing interceptor.
//
// The SDK also installs on the worker, outside the activity pipeline, a client
// interceptor that implements interceptor.WorkerInterceptor too: give such an
// interceptor here only, not to WithWorkerInterceptor as well.
//
// It panics if v is neither.
func WithClientInterceptor(v any) Option {
	constructor := lakta.ConstructorFor[interceptor.ClientInterceptor]("temporal.WithClientInterceptor", v)
	return func(m *Config) { m.ClientInterceptors = append(m.ClientInterceptors, constructor) }
}
