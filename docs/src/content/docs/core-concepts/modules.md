---
title: Modules
description: The Module interface and its variants — sync, async, configurable, named, provider, and dependent.
---

Every piece of functionality in Lakta is a **module**. A module is a Go struct that implements one or more module interfaces.

## Base interface

```go
type Module interface {
    Init(ctx context.Context) error
    Shutdown(ctx context.Context) error
}
```

Use `Init` to build the module's state and register the values it provides in DI. Use `Shutdown` to release resources.

Application code rarely needs to implement `Module` directly: `lakta.Provide(constructors...)` returns a module that builds values from constructor functions. See [Dependency Injection](/lakta/core-concepts/dependency-injection/).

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

## Provider

Declares what types this module registers in DI. The runtime uses this to resolve Init order automatically:

```go
type Provider interface {
    Provides() []reflect.Type
}
```

```go
func (m *MyModule) Provides() []reflect.Type {
    return []reflect.Type{reflect.TypeOf((*MyService)(nil))}
}
```

Every type listed here must be registered with `lakta.ProvideValue` during `Init`, not in `Start` or `StartAsync`: dependents are built during their own `Init`. Do I/O such as connecting in `Start`/`StartAsync`.

## Dependent

Declares what types this module needs before its `Init` runs:

```go
type Dependent interface {
    Dependencies() (required, optional []reflect.Type)
}
```

```go
func (m *MyModule) Dependencies() (required, optional []reflect.Type) {
    required = []reflect.Type{reflect.TypeOf((*pgxpool.Pool)(nil))}
    optional = []reflect.Type{reflect.TypeOf((*slog.Logger)(nil))}
    return
}
```

**Required** deps that no module provides cause a startup error before any `Init` fires. A required dep that its provider declared but did not register during `Init` fails startup just before the dependent's `Init`. **Optional** deps are silently skipped if unavailable.

Together, `Provider` and `Dependent` let the runtime topologically sort modules — you don't need to pass them to `NewRuntime` in any particular order. See [Module Lifecycle](/lakta/getting-started/lifecycle/) for details.

## Configurable

Modules that load from the config file:

```go
type Configurable interface {
    ConfigPath() string
    LoadConfig(*koanf.Koanf) error
}
```

The runtime calls `LoadConfig` automatically before `Init` when `ConfigPath()` exists in the loaded config. It passes the whole config; the module unmarshals the sub-tree at `ConfigPath()`.

## NamedModule

Gives a module instance a name, which selects its config block:

```go
type NamedModule interface {
    Name() string
}
```

Embed `lakta.NamedBase` and call `NewNamedBase(name)` for a ready-made implementation. See [Multi-instance Modules](/lakta/core-concepts/multi-instance/).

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
