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
├── config.go   # Config struct, options, domain methods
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

type Config struct {
    // Name is the instance name. It selects the config block, so it is not
    // itself read from config.
    Name string `koanf:"-"`

    Host    string        `koanf:"host"`
    Port    uint16        `koanf:"port"`
    Timeout time.Duration `koanf:"timeout"`
}

func NewDefaultConfig() Config {
    return Config{
        Name:    config.DefaultInstanceName,
        Host:    "localhost",
        Port:    8080,
        Timeout: 5 * time.Second,
    }
}

func NewConfig(options ...Option) Config {
    return config.Apply(NewDefaultConfig(), options...)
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

func WithHost(host string) Option {
    return func(c *Config) { c.Host = host }
}
```

Options set defaults in code; values from the config file, environment and flags are unmarshalled on top of them before `Init`. Fields that cannot come from config (functions, interfaces, the instance name) are tagged `koanf:"-"`.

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

- `config.Base[Config]` supplies `Name()`, `ConfigPath()`, `LoadConfig()` and `DescribeConfig()`. `config.NewBase` binds the instance to its config path, which follows the `modules.<category>.<type>.<instance>` convention (here `modules.app.mymodule.default`), and to the struct that path is loaded into. Build it in `NewModule`, after the config, because it takes a pointer to the module's own `config` field. The runtime calls `LoadConfig` before `Init` when the path exists in the loaded config, so `Init` sees the final values. `DescribeConfig` loads into a copy; [describe mode](/lakta/core-concepts/configuration/#describe-mode) uses it to print the configuration without initializing anything.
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

The runtime asks after loading the module's config. A module that reports `false` is skipped entirely: `Init`, `Start`, `StartAsync`, `Shutdown` and the reload callbacks are never called, and its state in `RuntimeInfo` is `disabled`. Nothing it would have provided is registered. A module or constructor that requires one of those types fails startup with an error naming the disabled module:

```
constructor main.NewHandlers requires *mymodule.MyService: *mymodule.Module would provide it but is disabled: unmet module dependency
```

A dependent that can work without the module takes `lakta.Optional[*mymodule.MyService]` instead.

## Supporting several instances

Values are registered per instance name, so two instances of a module with different names can run in one runtime (see [Multi-instance Modules](/lakta/core-concepts/multi-instance/)). For that to work the module itself must keep its instances apart:

- Build `config.Base` from the configured name, as above. It gives each instance its own config block and the name its results are registered under.
- Put `m.Name()` in every name that has to be unique in a shared registry. A health registry rejects a second check with the same name, which is why the check above is named `"mymodule-" + m.Name()`.
- Tell instances apart on metrics and spans with an attribute carrying `m.Name()`. Use the key `lakta.InstanceAttribute` (`lakta.instance`), as the built-in modules do: `attribute.String(lakta.InstanceAttribute, m.Name())`.
- Keep state on the `Module` struct. A package-level variable, `sync.Once` or registry is shared by every instance.
- Helpers that look a value up from the context should accept an instance name and use `lakta.InvokeNamed[T](ctx, name)`, as `pgx.QNamed` does.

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
