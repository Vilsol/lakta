---
title: Modules
description: The module contract — Init, Shutdown, and the optional sync, async, configurable, named and disableable interfaces.
---

Every piece of functionality in Lakta is a **module**. A module is a Go struct with an `Init` method and a `Shutdown` method; further interfaces are optional.

## Base interface

```go
type Module interface {
    Shutdown(ctx context.Context) error
}
```

`Shutdown` releases the module's resources. It is the only method the interface lists.

## Init

Every module also has a method named `Init`. It is not part of the interface because its signature differs per module: the runtime finds it by name and reads the signature as the module's dependency declaration.

```go compile=decl imports="context,log/slog,github.com/Vilsol/lakta/pkg/lakta,github.com/hellofresh/health-go/v5"
type Client struct{ logger *slog.Logger }

type Module struct{}

func (m *Module) Init(ctx context.Context, logger *slog.Logger, h lakta.Optional[*health.Health]) (*Client, error) {
    return &Client{logger: logger}, nil
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

- **Parameters** are resolved from DI by type. A `context.Context` parameter receives the runtime context. A plain parameter is a required dependency. `lakta.Optional[T]` is a dependency the module can run without, and `lakta.Instances[T]` gives every instance of `T` by name; see [Dependency Injection](/lakta/core-concepts/dependency-injection/).
- **Results**, minus a trailing `error`, are registered in DI for other modules and constructors, under the module's instance name. A nil result is not registered, so a module can decline to provide a type.
- A non-nil `error` fails startup.

The simplest form, a module that needs nothing and provides nothing, is still valid:

```go
func (m *Module) Init(ctx context.Context) error
```

A module without an `Init` method fails `Runtime.Validate()` and startup with `module <type> has no Init method`.

The runtime sorts modules by these signatures, so `Init` runs after the `Init` of every module that provides one of its parameters. Do I/O such as connecting in `Start`/`StartAsync`, and return the value from `Init`: dependents are built during their own `Init`.

Application code rarely needs to write a module: `lakta.Provide(constructors...)` returns a module that builds values from constructor functions. See [Dependency Injection](/lakta/core-concepts/dependency-injection/).

## SyncModule

For long-running services that must block (HTTP servers, gRPC servers):

```go
type SyncModule interface {
    Module
    Start(ctx context.Context) error
}
```

`Start` runs concurrently with other modules and is expected to block until shutdown.

## AsyncModule

For background workers that run without blocking:

```go
type AsyncModule interface {
    Module
    StartAsync(ctx context.Context) error
}
```

`StartAsync` must return quickly; spawn goroutines inside it.

## Provider and Dependent

For the few cases an `Init` signature cannot express, a module can declare types explicitly. The runtime merges these declarations with what it reads from the signature:

```go
type Provider interface {
    Provides() []reflect.Type
}

type Dependent interface {
    Dependencies() (required, optional []reflect.Type)
}
```

The typical case is a type chosen by an option's type parameter. `grpcclient.WithClient[T]` registers a client of type `T` with `lakta.ProvideValue` during `Init`, and the module lists those types in `Provides()`. Every type listed in `Provides()` must be registered during `Init`, not in `Start` or `StartAsync`.

Of the built-in modules only `grpc/client`, `workflows/temporal` and `db/sql` implement either interface.

## ConstructorHolder

A module whose options accept application functions (routers, services, jobs) returns them from `Constructors()`. The runtime adds the functions' parameters to the module's dependencies:

```go
type ConstructorHolder interface {
    Constructors() []Constructor
}
```

See [Writing a Custom Module](/lakta/guides/custom-module/#accepting-application-constructors).

## Disableable

A module that configuration can switch off:

```go
type Disableable interface {
    Enabled() bool
}
```

The runtime calls `Enabled()` after loading the module's config. A module that reports `false` is not initialized, started or shut down, and its state in `RuntimeInfo` is `disabled`. Anything that requires a type it would have provided fails startup with an error naming the disabled module. The actuator module is disabled this way by default.

## Configurable

Modules that load from the config file:

```go
type Configurable interface {
    ConfigPath() string
    LoadConfig(*koanf.Koanf) error
}
```

The runtime calls `LoadConfig` automatically before `Init` when `ConfigPath()` exists in the loaded config. It passes the whole config; the module unmarshals the sub-tree at `ConfigPath()`. Every `Configurable` module is ordered after whatever provides `*koanf.Koanf`, without declaring it.

A module whose config can be checked before `Init` also implements `ConfigValidator`:

```go
type ConfigValidator interface {
    ValidateConfig() error
}
```

The runtime calls it after `LoadConfig`, unless the module is disabled, and reports every module's config problems together before initializing anything further. See [Configuration](/lakta/core-concepts/configuration/#checks-at-startup).

Embed `config.Base[Config]` instead of writing these methods. It supplies `ConfigPath()`, a `LoadConfig()` that rejects unknown keys, a `ValidateConfig()` that enforces `required`/`enum` tags and `Validate()` methods, and also `Name()`, `DescribeConfig()` and the methods behind describe mode and reload reporting (the full list is in [Configuration](/lakta/core-concepts/configuration/#writing-a-configurable-module)):

```go compile=decl imports="github.com/Vilsol/lakta/pkg/config"
type Config struct {
    Name string `koanf:"-"`
    Host string `koanf:"host"`
}

type Module struct {
    config.Base[Config]

    config Config
}

func NewModule(name string) *Module {
    m := &Module{config: Config{Name: name}}
    m.Base = config.NewBase("app", "mymodule", m.config.Name, &m.config)

    return m
}
```

## NamedModule

Gives a module instance a name. The name selects its config block and is the instance name its `Init` results are registered under; a module without a name uses `default`:

```go
type NamedModule interface {
    Name() string
}
```

`config.Base` implements it for configurable modules. A module without configuration can embed `lakta.NamedBase` and call `NewNamedBase(name)`. See [Multi-instance Modules](/lakta/core-concepts/multi-instance/).

## SyncCtx

When an interceptor set up during `Init` needs the runtime context (only available at `Start` time), embed `lakta.SyncCtx`:

```go
type MyModule struct {
    lakta.SyncCtx
}

func (m *MyModule) Init(ctx context.Context) error {
    // register an interceptor that calls m.RuntimeCtx() later
    return nil
}
```

The runtime injects the context before calling `Start`.
