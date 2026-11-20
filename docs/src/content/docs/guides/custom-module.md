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
    "github.com/knadh/koanf/v2"
    "github.com/samber/oops"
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

func (c *Config) LoadFromKoanf(k *koanf.Koanf, path string) error {
    return oops.Wrapf(config.UnmarshalKoanf(c, k, path), "failed to unmarshal config")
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

Options set defaults in code; values from the config file, environment and flags are unmarshalled on top of them by `LoadFromKoanf`. Fields that cannot come from config (functions, interfaces, the instance name) are tagged `koanf:"-"`.

## module.go

```go
package mymodule

import (
    "context"
    "reflect"

    "github.com/Vilsol/lakta/pkg/config"
    "github.com/Vilsol/lakta/pkg/lakta"
    "github.com/knadh/koanf/v2"
)

type MyService struct {
    Address string
}

type Module struct {
    lakta.NamedBase

    config Config
}

func NewModule(options ...Option) *Module {
    cfg := NewConfig(options...)
    return &Module{
        NamedBase: lakta.NewNamedBase(cfg.Name),
        config:    cfg,
    }
}

func (m *Module) ConfigPath() string {
    return config.ModulePath("app", "mymodule", m.config.Name)
}

func (m *Module) LoadConfig(k *koanf.Koanf) error {
    return m.config.LoadFromKoanf(k, m.ConfigPath())
}

// DescribeConfig reports the effective config without changing the module.
func (m *Module) DescribeConfig(k *koanf.Koanf) (any, error) {
    cfg := m.config
    err := cfg.LoadFromKoanf(k, m.ConfigPath())
    return cfg, err
}

func (m *Module) Init(ctx context.Context) error {
    lakta.ProvideValue(ctx, &MyService{Address: m.config.Address()})
    return nil
}

func (m *Module) Provides() []reflect.Type {
    return []reflect.Type{reflect.TypeFor[*MyService]()}
}

func (m *Module) Dependencies() (required, optional []reflect.Type) {
    return nil, []reflect.Type{reflect.TypeFor[*koanf.Koanf]()}
}

func (m *Module) Shutdown(_ context.Context) error {
    return nil
}
```

What each method is for:

- `ConfigPath` follows the `modules.<category>.<type>.<instance>` convention; here it is `modules.app.mymodule.default`. The runtime calls `LoadConfig` before `Init` when that path exists in the loaded config, so `Init` sees the final values.
- `DescribeConfig` loads into a copy. [Describe mode](/lakta/core-concepts/configuration/#describe-mode) uses it to print the configuration without initializing anything.
- `Init` registers the value with `lakta.ProvideValue`. Register during `Init`, not `Start`: dependents are constructed during their own `Init`, before anything starts.
- `Provides` lists exactly the types `Init` registers. The runtime uses it to order modules and to check that every required dependency has a provider.
- `Dependencies` lists what the module reads from DI. `*koanf.Koanf` is optional here, which orders the module after the config module when there is one and still lets it run with defaults when there is none. Put a type in `required` when `Init` cannot work without it; startup then fails before any `Init` if nothing provides it.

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

func (m *Module) Dependencies() (required, optional []reflect.Type) {
    return lakta.DependenciesOf(m.config.routes...), nil
}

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
- Returning `lakta.DependenciesOf(...)` as the required dependencies is what makes the runtime initialize the providers first and reject a missing one before any `Init`.
- `Call` returns the function's results without the trailing `error`; a non-nil error is returned as `Call`'s error.
- For a function that runs repeatedly (a job, a per-message handler), call `Bind(ctx)` once in `Init`. It resolves the dependencies immediately and returns a function to invoke on each run.

`pkg/grpc/server` (`WithService`) and `pkg/http/fiber` (`WithRouter`) are the reference implementations.

## Testing your module

See [Testing with testkit](/lakta/guides/testing/) for how to write unit tests without a full runtime.
