---
title: Writing a Custom Module
description: Step-by-step guide to building a production-ready Lakta module.
---

This guide builds a complete custom module from scratch, following the conventions used by the built-in modules.

If all you need is to construct an application value from its dependencies, you do not need a module: pass a constructor to [`lakta.Provide`](/lakta/core-concepts/dependency-injection/). Write a module when the code has its own configuration, lifecycle (`Start`, `Shutdown`), or is reused across services.

## File structure

Modules live in two files:

```
pkg/mymodule/
├── config.go   # Config struct, defaults, validation, options, domain methods
└── module.go   # Module struct, lifecycle methods
```

## config.go

```go
package mymodule

import (
    "fmt"
    "time"

    "github.com/Vilsol/lakta/pkg/config"
)

// Config configures the mymodule client.
type Config struct {
    // Name is the instance name. It selects the config block, so it is not
    // itself read from config.
    Name string `koanf:"-"`

    // Host is the server to connect to.
    Host string `koanf:"host" required:"true"`

    // Port is the server port.
    Port uint16 `koanf:"port" required:"true"`

    // Scheme selects the transport.
    Scheme string `enum:"http,https" koanf:"scheme" required:"true"`

    // Timeout bounds each request.
    Timeout time.Duration `koanf:"timeout"`
}

// NewDefaultConfig is the only place defaults are defined.
func NewDefaultConfig() Config {
    return Config{
        Name:    config.DefaultInstanceName,
        Host:    "localhost",
        Port:    8080,
        Scheme:  "http",
        Timeout: 5 * time.Second,
    }
}

func NewConfig(options ...Option) Config {
    return config.Apply(NewDefaultConfig(), options...)
}

// Validate holds the rules tags cannot express.
func (c *Config) Validate() error {
    if c.Timeout <= 0 {
        return fmt.Errorf("timeout must be positive, got %s", c.Timeout)
    }
    return nil
}

// Address is a domain method: it turns config fields into the value the
// module actually needs.
func (c *Config) Address() string {
    return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

type Option func(*Config)

func WithName(name string) Option {
    return func(c *Config) { c.Name = name }
}
```

The parts:

- **Fields and tags.** Every setting is an exported field with a `koanf` tag naming its config key. Loading is strict: a key in the module's block without a matching field fails startup, so a field is the only way to accept a setting, apart from the fields of a wrapped library's config struct (see [Exposing a library's config struct](#exposing-a-librarys-config-struct)). Fields that cannot come from config (functions, interfaces, the instance name) are tagged `koanf:"-"`.
- **`NewDefaultConfig`** is the single source of defaults. Do not replace a zero with a fallback later, in `Init` or in a domain method: the generated documentation shows what `NewDefaultConfig` returns, and a user who writes `0` means zero. If zero is not usable, reject it in `Validate`.
- **`required:"true"`** rejects a field left at its zero value. **`enum:"a,b"`** rejects a string outside the list; an empty string passes unless the field is also `required`. A loaded value that matches a listed one in a different case is rewritten to the listed spelling, so the module only ever sees `http` or `https`, never `HTTP`.
- **`Validate() error`** is for everything else: ranges, combinations of fields, "required when enabled". Name the key in the error; the module's config path is prefixed for you. A nested config struct, including the element type of a map or list of blocks, can have its own `Validate`; it is found and called the same way.
- **No per-field options.** `Option` is `func(*Config)`, so application code sets fields directly and needs no `WithHost`:

  ```go compile=skip
  mymodule.NewModule(func(c *mymodule.Config) {
      c.Host = "search.internal"
      c.Timeout = 2 * time.Second
  })
  ```

  Write a named option only for what a field assignment cannot do: the instance name, and code-only values such as callbacks or constructors (see [Accepting application constructors](#accepting-application-constructors)).

Values set in code are defaults for that service. The module's config block is loaded on top of them before `Init`, then the result is validated; see [Configuration](/lakta/core-concepts/configuration/#sources-lowest--highest-priority) for the full order. A violation is reported with its full key:

```
modules.app.mymodule.default.scheme must be one of http, https, got "ftp"
modules.app.mymodule.default: timeout must be positive, got 0s
```

## module.go

```go
package mymodule

import (
    "context"
    "log/slog"

    "github.com/Vilsol/lakta/pkg/config"
    "github.com/Vilsol/lakta/pkg/lakta"
    "github.com/hellofresh/health-go/v5"
)

type MyService struct {
    Address string

    logger *slog.Logger
}

func (s *MyService) Ready(_ context.Context) error { return nil }

type Module struct {
    config.Base[Config]

    config Config
}

func NewModule(options ...Option) *Module {
    m := &Module{config: NewConfig(options...)}
    m.Base = config.NewBase("app", "mymodule", m.config.Name, &m.config)

    return m
}

func (m *Module) Init(_ context.Context, logger *slog.Logger, h lakta.Optional[*health.Health]) (*MyService, error) {
    svc := &MyService{Address: m.config.Address(), logger: logger}

    if registry, ok := h.Get(); ok {
        err := registry.Register(health.Config{Name: "mymodule-" + m.Name(), Check: svc.Ready})
        if err != nil {
            return nil, err
        }
    }

    return svc, nil
}

func (m *Module) Shutdown(_ context.Context) error {
    return nil
}
```

What each part is for:

- `config.Base[Config]` supplies `Name()`, `ConfigPath()`, `LoadConfig()`, `ValidateConfig()`, `DescribeConfig()`, `DefaultConfig()`, `CodeConfig()` and `ConfigChanges()`. `config.NewBase` binds the instance to its config path, which follows the `modules.<category>.<type>.<instance>` convention (here `modules.app.mymodule.default`), and to the struct that path is loaded into. Build it in `NewModule`, after the config, because it takes a pointer to the module's own `config` field. The runtime calls `LoadConfig` before `Init` when the path exists in the loaded config, then `ValidateConfig`, so `Init` sees final values that have passed the tags and `Validate`. `DescribeConfig` loads into a copy; [describe mode](/lakta/core-concepts/configuration/#describe-mode) uses it to print the configuration without initializing anything. `NewBase` also records the config as it is at that moment, the defaults plus the options: `DefaultConfig` and `CodeConfig` return copies of it, and `ConfigChanges` tells the runtime which keys a config reload changed (see [Applying config changes without a restart](#applying-config-changes-without-a-restart)).
- `Init` is found by name, not through an interface: its signature is the module's dependency declaration. The runtime resolves each parameter from DI (a `context.Context` parameter receives the runtime context) and orders the module after whatever provides them.
- `logger *slog.Logger` is a required dependency. If no module provides `*slog.Logger`, startup fails before any `Init` runs.
- `h lakta.Optional[*health.Health]` is a dependency the module can run without. `Get()` returns the value and whether anything provides it. The module is still ordered after the health module when there is one.
- The results, minus the trailing `error`, are what the module provides: `*MyService` is registered under this module's instance name. A nil result is not registered. Do the registration in `Init`, not `Start`: dependents are constructed during their own `Init`, before anything starts.
- `Shutdown` is the only method the `lakta.Module` interface requires.

A module that embeds `config.Base` is ordered after the config module automatically. There is no `Provides()` or `Dependencies()` to write; those remain only for types a signature cannot express, see [Dependency Injection](/lakta/core-concepts/dependency-injection/#module-authors).

```yaml
modules:
  app:
    mymodule:
      default:
        host: "0.0.0.0"
        port: 9000
        timeout: 2s
```

Application code receives the service as a constructor parameter:

```go compile=skip
lakta.NewRuntime(
    config.NewModule(config.WithConfigDirs(".")),
    tint.NewModule(),
    slog.NewModule(),
    mymodule.NewModule(),
    lakta.Provide(func(svc *mymodule.MyService) *Handlers { return &Handlers{svc: svc} }),
)
```

## Making it a SyncModule

If your module runs a long-lived server, implement `Start`. It blocks until the server stops; `Shutdown` is what stops it:

```go compile=skip
func (m *Module) Start(ctx context.Context) error {
    if err := m.server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
        return err
    }
    return nil
}

func (m *Module) Shutdown(ctx context.Context) error {
    return m.server.Shutdown(ctx)
}
```

Build the server in `Init` and do the I/O (listening, dialing) in `Start` or `StartAsync`.

The runtime shuts the service down as soon as any `Start` returns, so a `SyncModule` with nothing to serve must still block until `ctx` is done.

## Letting configuration switch the module off

Implement `Enabled() bool` (`lakta.Disableable`) when configuration can turn the module off:

```go compile=decl imports="context"
type Config struct {
    Enabled bool `koanf:"enabled"`
}

type Module struct {
    config Config
}

func (m *Module) Enabled() bool { return m.config.Enabled }

func (m *Module) Init(context.Context) error { return nil }

func (m *Module) Shutdown(context.Context) error { return nil }
```

The runtime asks after loading the module's config. A module that reports `false` is skipped entirely: its config is not validated, `Init`, `Start`, `StartAsync`, `Shutdown` and the reload callbacks are never called, and its state in `RuntimeInfo` is `disabled`. Nothing it would have provided is registered. A module or constructor that requires one of those types fails startup with an error naming the disabled module:

```
constructor main.NewHandlers requires *mymodule.MyService: *mymodule.Module would provide it but is disabled: unmet module dependency
```

A dependent that can work without the module takes `lakta.Optional[*mymodule.MyService]` instead.

## Applying config changes without a restart

By default a changed config value reaches a module only at the next start. To apply some settings while the service runs, implement `OnReload(k *koanf.Koanf)` (`lakta.HotReloadable`) and tag the fields it applies with `reload:"true"`:

```go compile=decl imports="context,log/slog,sync/atomic,github.com/Vilsol/lakta/pkg/config,github.com/knadh/koanf/v2"
type Config struct {
    Name string `koanf:"-"`

    // Host is dialed once, in Init, so a change needs a restart.
    Host string `koanf:"host" required:"true"`

    // Limit is read on every request, so a reload can apply it.
    Limit int64 `koanf:"limit" reload:"true"`
}

type Module struct {
    config.Base[Config]

    config Config
    limit  atomic.Int64
}

func (m *Module) Init(context.Context) error {
    m.limit.Store(m.config.Limit)
    return nil
}

func (m *Module) OnReload(k *koanf.Koanf) {
    cfg := m.CodeConfig()

    if err := config.UnmarshalKoanf(&cfg, k, m.ConfigPath()); err != nil {
        slog.Error("failed to reload mymodule config", slog.Any("error", err))
        return
    }

    if err := config.Validate(&cfg, m.ConfigPath()); err != nil {
        slog.Error("reloaded mymodule config is invalid; keeping the previous one", slog.Any("error", err))
        return
    }

    m.limit.Store(cfg.Limit)
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

- **The runtime calls `OnReload`** with the new configuration after every reload, for each initialized module that is not disabled. It runs while the service is serving, so guard what it changes (an atomic, a mutex), and it runs under the config module's write lock, so do not call back into the config module from it.
- **Start from `m.CodeConfig()`**, which `config.Base` supplies: a copy of the config as `NewModule` built it. Loading the new block over it gives the same result a restart would. Loading over the current `m.config` would keep values from the previous load for keys that were removed since, and starting from `NewDefaultConfig()` would lose what the `NewModule` options set.
- **Load and validate as the runtime does**, with `config.UnmarshalKoanf` and `config.Validate`, and keep the previous settings when either fails. `OnReload` returns nothing: log the error.
- **`reload:"true"`** marks a field that `OnReload` applies. On a block, map or slice it covers every key under it. The tag does not make anything reload by itself. The runtime uses it to log, on each reload, which changed keys were applied and which only take effect after a restart, and the generated reference, the JSON Schema and describe mode mark the key as reloadable; see [Reloadable settings](/lakta/core-concepts/configuration/#reloadable-settings). Tag exactly the fields `OnReload` handles: a change to an untagged field is reported as needing a restart.

In a test, call `m.OnReload(k)` directly with a new `*koanf.Koanf`; [Hot-reload testing](/lakta/guides/testing/#hot-reload-testing) shows how to build one.

## Exposing a library's config struct

A module that wraps a library configured through a struct does not need a key for every field of it. Declare a [`native` block](/lakta/core-concepts/configuration/#the-native-block) typed as the library struct, and every plain-data field of that struct can be set from configuration by the snake_case name of the Go field:

```go compile=decl imports="time,github.com/Vilsol/lakta/pkg/config,github.com/gofiber/fiber/v3"
type Config struct {
    Name string `koanf:"-"`

    // ReadTimeout bounds reading a full request including its body.
    ReadTimeout time.Duration `koanf:"read_timeout" native:"ReadTimeout"`

    // Native sets the fiber.Config fields this Config has no key of its own
    // for, by the snake_case name of the field.
    Native config.Native[fiber.Config] `koanf:"native"`
}

func NewDefaultConfig() Config {
    return Config{
        Name:        config.DefaultInstanceName,
        ReadTimeout: 30 * time.Second,
        Native:      config.NewNative(fiber.Config{ServerHeader: "mymodule"}),
    }
}

// ToFiberConfig builds the library struct: the native block first, then the
// module's own keys on top.
func (c *Config) ToFiberConfig() fiber.Config {
    cfg := fiber.Config{}
    c.Native.Apply(&cfg)

    cfg.ReadTimeout = c.ReadTimeout

    return cfg
}
```

- **`Native config.Native[T]`** must have the key `native` and sit directly in the config struct. Under any other key, or nested in a block, map or list, loading fails. Functions, interfaces and channels of `T` are never keys, so they need no handling.
- **`config.NewNative(T{...})`** in `NewDefaultConfig` sets the module's defaults for the library: the non-zero plain-data fields of the literal. Configuration is loaded over them key by key. A field left out has no default, and the generated reference shows "the library's own" for it.
- **The `native:"GoField"` tag** goes on a key of the module that owns a library field. It takes the field out of the block, so the setting has one place: `native.read_timeout` is rejected with an error naming `read_timeout`. The tag names the Go field, a path for a nested one (`native:"ConnConfig.Host"`), and several separated by commas. Put the same tag on the `Native` field itself for library fields the module sets in code, as the management server does with `native:"TLSConfig"`.
- **`Apply(&cfg)`** sets the fields that have a key set and leaves every other field as it is. The entries of a map are added to those the struct already has. Call it before assigning the module's own keys, so that those win.
- **Secrets.** A native key cannot carry a `secret` tag, so describe mode prints its value. Reserve a library field that holds a secret for a key of the module tagged `secret:"true"`.

A module that builds several library structs declares a struct under `native` instead, with one keyed `config.Native` per part. A reserving tag then starts with the part's key:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/config,go.temporal.io/sdk/client,go.temporal.io/sdk/worker"
type Config struct {
    Target string       `koanf:"target" native:"client.HostPort"`
    Native NativeConfig `koanf:"native"`
}

type NativeConfig struct {
    Client config.Native[client.Options] `koanf:"client"`
    Worker config.Native[worker.Options] `koanf:"worker"`
}
```

Add a test that calls `config.CheckNative` with the default config:

```go compile=skip
func TestNativeTags(t *testing.T) {
    testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}
```

It fails when a `native` tag names a field the library struct does not have, when `NewNative` sets a default for a reserved field, and when a block is declared outside the `native` key. A library upgrade that renames or removes a reserved field then breaks this test instead of silently reopening the field in the block.

The block needs nothing else. `config.Base` loads and checks it with the rest of the config, the [generated documentation](/lakta/guides/config-docgen/) lists its keys with the library's doc comments, and its keys are never reported as reloadable. A struct bound with `config.Bind` can declare one the same way.

## Supporting several instances

Values are registered per instance name, so two instances of a module with different names can run in one runtime (see [Multi-instance Modules](/lakta/core-concepts/multi-instance/)). For that to work the module itself must keep its instances apart:

- Build `config.Base` from the configured name, as above. It gives each instance its own config block and the name its results are registered under.
- Put `m.Name()` in every name that has to be unique in a shared registry. A health registry rejects a second check with the same name, which is why the check above is named `"mymodule-" + m.Name()`.
- Tell instances apart on metrics and spans with an attribute carrying `m.Name()`. Use the key `lakta.InstanceAttribute` (`lakta.instance`), as the built-in modules do: `attribute.String(lakta.InstanceAttribute, m.Name())`. A module that serves requests, makes calls or runs tasks does not create instruments for that at all: it uses `pkg/telemetry`, which adds the attribute itself (see [Telemetry of a module](#telemetry-of-a-module)).
- Keep state on the `Module` struct. A package-level variable, `sync.Once` or registry is shared by every instance.
- Helpers that look a value up from the context should accept an instance name and use `lakta.InvokeNamed[T](ctx, name)`, as `pgx.QNamed` does.

## Telemetry of a module

A module that serves requests, makes calls or runs background tasks reports them through `pkg/telemetry`, as the built-in transports do. The service's dashboards and alerts then cover it without a query of their own: it emits the same [metrics and spans](/lakta/reference/telemetry/), with its own value for `lakta.transport`.

```go compile=decl
import (
    "context"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
    "github.com/Vilsol/lakta/pkg/lakta"
    "github.com/Vilsol/lakta/pkg/telemetry"
    "go.opentelemetry.io/otel/metric"
    "go.opentelemetry.io/otel/propagation"
    "go.opentelemetry.io/otel/trace"
)

type Module struct {
    name   string
    server *telemetry.Server
}

func (m *Module) Init(
    tp lakta.Optional[trace.TracerProvider],
    mp lakta.Optional[metric.MeterProvider],
    propagator lakta.Optional[propagation.TextMapPropagator],
) error {
    server, err := telemetry.NewServer(telemetry.ProvidersFrom(tp, mp, propagator), "mqtt", m.name)
    if err != nil {
        return err
    }

    m.server = server

    return nil
}

// serve runs one message through its handler.
func (m *Module) serve(ctx context.Context, topic string, headers propagation.MapCarrier, handle func(context.Context) error) error {
    ctx, call := m.server.Start(ctx, topic, topic, headers)
    err := handle(ctx)
    call.End(apperrors.CodeOf(err), err)

    return err
}
```

- **Take the three providers as optional parameters** and hand them to `telemetry.ProvidersFrom`. It uses what the otel module put in DI and the process-wide providers otherwise, the one rule every lakta module follows. A module that reads `otel.GetTracerProvider()` itself goes silent in a service whose otel instance has `global: false`.
- **The procedure must come from a bounded set**: a route pattern, a method, a job name. A raw path or an ID creates a series per value.
- **`Start` and `End` bracket one request.** `telemetry.NewClient` does the same for outbound calls, writing the trace context into the carrier instead of reading it. `telemetry.Task` returns a `lakta.TaskMiddleware` for the telemetry slot of a module that runs tasks.
- **An error boundary reports what it answered** with `lakta.ReportOutcome(ctx, code, err)`: the canonical code the caller is told and the error the handler returned. `End` prefers that report to its own arguments, so the metric and the span carry the answer even when the boundary sits further in and hands back an opaque error.
- **Instruments of the module's own** (a queue depth, a cache size) take the `metric.MeterProvider` the same way and carry the `lakta.instance` attribute.

## Accepting application constructors

A module that hosts application code — routes, service implementations, jobs — can let the application pass a function and resolve that function's parameters from DI. `lakta.NewConstructor` wraps the function; its second argument lists the parameter types the module supplies itself. A `context.Context` parameter is always filled with the context passed to `Call`. Every other parameter is a DI dependency.

```go compile=decl imports="context,fmt,net/http,reflect,github.com/Vilsol/lakta/pkg/lakta"
type Config struct {
    routes []lakta.Constructor
}

type Option func(*Config)

// WithRoutes adds a function that registers routes. It takes the
// *http.ServeMux, optionally a context.Context, and any number of
// dependencies resolved from DI; it may return an error.
func WithRoutes(fn any) Option {
    c := lakta.NewConstructor(fn, reflect.TypeFor[*http.ServeMux]())
    if len(c.Provides()) > 0 {
        panic(fmt.Sprintf("mymodule: routes function %s must return nothing or an error", c.Name()))
    }

    return func(cfg *Config) { cfg.routes = append(cfg.routes, c) }
}

type Module struct {
    config Config
    mux    *http.ServeMux
}

func (m *Module) Init(ctx context.Context) error {
    m.mux = http.NewServeMux()

    for _, routes := range m.config.routes {
        if _, err := routes.Call(ctx, m.mux); err != nil {
            return err
        }
    }

    return nil
}

// Constructors hands the routes functions to the runtime, which adds their
// DI parameters to the module's dependencies.
func (m *Module) Constructors() []lakta.Constructor { return m.config.routes }

func (m *Module) Shutdown(context.Context) error { return nil }
```

The application then writes:

```go compile=skip
mymodule.NewModule(
    mymodule.WithRoutes(func(mux *http.ServeMux, h *Handlers) {
        mux.HandleFunc("GET /orders", h.listOrders)
    }),
)
```

The parts that matter:

- `NewConstructor` panics when `fn` is not a non-variadic function. Calling it inside the option surfaces the mistake where the option is used, before anything starts. Validate the rest of the shape there too, as `WithRoutes` does for results.
- `Constructors()` (`lakta.ConstructorHolder`) is what makes the runtime initialize the providers first and reject a missing one before any `Init`. Plain parameters of the functions become required dependencies of the module; `lakta.Optional[T]` and `lakta.Instances[T]` parameters only order the module after their providers.
- `Call` returns the function's results without the trailing `error`; a non-nil error is returned as `Call`'s error.
- For a function that runs repeatedly (a job, a per-message handler), call `Bind(ctx)` once in `Init`. It resolves the dependencies immediately and returns a function to invoke on each run.

`pkg/grpc/server` (`WithService`) and `pkg/http/fiber` (`WithRouter`) are the reference implementations.

## Testing your module

See [Testing with testkit](/lakta/guides/testing/) for how to write unit tests without a full runtime.
