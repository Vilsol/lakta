---
title: Dependency Injection
description: Constructor injection resolved once at startup, with a typed lookup as the fallback.
---

Application code receives its dependencies as plain function parameters. You write a constructor, hand it to the runtime, and the runtime calls it once at startup with the values other modules and constructors provide. Dependencies are matched by Go type.

A dependency nothing provides stops the service at startup instead of failing on the first request that needs it.

## Providing application values

`lakta.Provide` returns a module that builds values from constructor functions. Each parameter is resolved from DI; each result (minus a trailing `error`) is registered for others to depend on.

```go compile=decl imports="database/sql,github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/db/drivers/pgx,github.com/Vilsol/lakta/pkg/lakta"
type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

type Orders struct{ store *Store }

func NewOrders(store *Store) (*Orders, error) { return &Orders{store: store}, nil }

func newRuntime() *lakta.Runtime {
    return lakta.NewRuntime(
        config.NewModule(),
        pgx.NewModule(),                    // provides *pgxpool.Pool and *sql.DB
        lakta.Provide(NewOrders, NewStore), // NewStore runs first: NewOrders needs its result
    )
}
```

Constructors passed to one `Provide` call may depend on each other in any order. A constructor that returns a non-nil error fails startup. The runtime orders `Provide` after the modules its constructors depend on, wherever it appears in the `NewRuntime` argument list.

A constructor may also take a `context.Context` parameter; it receives the context `Init` runs with.

## Options that accept constructors

Modules that host application code accept a function and resolve its parameters the same way, so handlers, routers and jobs hold their dependencies as struct fields or closure variables:

| Option | Accepted function |
|--------|-------------------|
| `grpcserver.WithService(desc, fn)` | `func(deps...) Service`, optionally with an `error` result; or the implementation itself |
| `fiberserver.WithRouter(fn)` | `func(app *fiber.App, deps...)`, optionally with a `context.Context` parameter and an `error` result |
| `connect.WithService(fn)` | `func(deps...) connect.ServiceRegistrar`, optionally with an `error` result; or a `ServiceRegistrar` |
| `connect.WithHandler(path, fn)` | `func(deps...) http.Handler`, optionally with an `error` result; or an `http.Handler` |
| `temporal.WithRegistrar(fn)` | `func(w worker.Worker, deps...)`, optionally with a `context.Context` parameter and an `error` result |
| `scheduler.WithJob(name, schedule, fn)` | `func(deps...) error`, optionally with a `context.Context` parameter |

```go compile=skip
lakta.NewRuntime(
    config.NewModule(),
    pgx.NewModule(),
    sql.NewModule(), // provides *squirrel.StatementBuilderType
    grpcserver.NewModule(
        grpcserver.WithService(&v1.DataService_ServiceDesc, NewServer),
    ),
)

type DataServer struct {
    v1.UnimplementedDataServiceServer

    db *squirrel.StatementBuilderType
}

func NewServer(db *squirrel.StatementBuilderType) *DataServer {
    return &DataServer{db: db}
}
```

## What can be a parameter

Any type registered in DI:

- types a module's `Init` returns, such as `*slog.Logger`, `*koanf.Koanf`, `*pgxpool.Pool`, `*sql.DB`, `*health.Health`, or a Temporal `client.Client`;
- typed gRPC clients registered with `grpcclient.WithClient` (for example `v1.DataServiceClient`);
- results of constructors passed to `lakta.Provide`.

DI is keyed by the exact Go type. A constructor that returns `*Store` provides `*Store`, not the interfaces `*Store` implements; return the interface type from the constructor if that is what consumers ask for.

Each value is also registered under the instance name of the module that provided it (`default` for unnamed modules and for `lakta.Provide`). A plain parameter resolves to the only instance of its type, or to the one named `default` when there are several. Two providers of one type under one instance name are rejected before anything initializes. See [Multi-instance Modules](/lakta/core-concepts/multi-instance/).

### Optional dependencies

Wrap a parameter in `lakta.Optional[T]` when the code can run without it. `Get()` returns the value and whether anything provides it:

```go compile=decl imports="log/slog,github.com/Vilsol/lakta/pkg/lakta"
type Store struct{ logger *slog.Logger }

func NewStore(logger lakta.Optional[*slog.Logger]) *Store {
    l, ok := logger.Get()
    if !ok {
        l = slog.Default()
    }

    return &Store{logger: l}
}
```

A missing optional dependency is not an error. When a provider exists, the constructor still runs after it.

### All instances of a type

`lakta.Instances[T]` gives every instance of `T` by the name of the module instance that provided it. Use it when a module runs more than once, for example a primary and a replica database:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/lakta,github.com/jackc/pgx/v5/pgxpool"
type Repo struct{ primary, replica *pgxpool.Pool }

func NewRepo(pools lakta.Instances[*pgxpool.Pool]) (*Repo, error) {
    primary, err := pools.Get("primary")
    if err != nil {
        return nil, err
    }

    replica, err := pools.Get("replica")
    if err != nil {
        return nil, err // lists the instance names that exist
    }

    return &Repo{primary: primary, replica: replica}, nil
}
```

`Names()` returns the registered names, sorted. Like `Optional`, an `Instances` parameter does not make the type required.

Both wrappers work in constructors passed to `lakta.Provide`, in functions passed to module options, and in a module's `Init`.

## Missing dependencies

Before any module initializes, the runtime checks that every required type is provided by some module. If not, `Run` returns an error naming the module that needs the type and the type itself:

```
module *grpcserver.Module requires type *squirrel.StatementBuilderType but no module provides it: unmet module dependency
```

For `lakta.Provide` the error names the constructor instead:

```
constructor main.NewStore requires type *sql.DB but no module provides it: unmet module dependency
```

A second check runs just before each module's `Init`: a required type whose provider is disabled by config, or did not register it during its own `Init`, is reported with both modules and the reason:

```
constructor main.NewHandlers requires *mymodule.MyService: *mymodule.Module would provide it but is disabled: unmet module dependency
constructor main.NewHandlers requires *mymodule.MyService: *mymodule.Module declares it but did not provide it during Init: unmet module dependency
```

Both errors match `errors.Is(err, lakta.ErrUnmetDependency)`. `Runtime.Validate()` runs the first check, plus cycle detection, without starting anything, which makes it usable in a test:

```go compile=test imports="github.com/Vilsol/lakta/pkg/lakta"
type Store struct{}
type Orders struct{}

newOrders := func(*Store) *Orders { return &Orders{} }

if err := lakta.NewRuntime(lakta.Provide(newOrders)).Validate(); err == nil {
    t.Fatal("expected an unmet dependency: nothing provides *Store")
}
```

## Ad-hoc lookup

`lakta.Invoke[T](ctx)` looks a value up by type from any context derived from the runtime context. gRPC, Fiber and Connect handlers receive the request context extended with the runtime's values, so the lookup works there too:

```go compile=decl imports="context,log/slog,github.com/Vilsol/lakta/pkg/lakta"
func logger(ctx context.Context) *slog.Logger {
    l, err := lakta.Invoke[*slog.Logger](ctx)
    if err != nil {
        return slog.Default()
    }
    return l
}
```

`lakta.MustInvoke[T](ctx)` panics instead of returning an error. `lakta.InvokeNamed[T](ctx, name)` looks up the value of one named instance; see [Multi-instance Modules](/lakta/core-concepts/multi-instance/#per-request-lookup).

Use these for optional dependencies and one-off lookups. For anything a handler needs on every request, prefer a constructor parameter: it is resolved once, it is checked at startup, and the type can be tested without a DI context.

## Without a runtime

`lakta.NewContext(parent)` returns a context with a fresh, empty DI container. Use it for one-off commands and tests that initialize modules by hand. `lakta.InitModule(ctx, m)` runs a module's `Init` the way the runtime does: parameters come from DI and results are registered.

```go compile=stmt imports="context,github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/lakta,github.com/knadh/koanf/v2"
ctx := lakta.NewContext(context.Background())

if err := lakta.InitModule(ctx, config.NewModule()); err != nil {
    panic(err)
}

k := lakta.MustInvoke[*koanf.Koanf](ctx)
_ = k
```

## Module authors

A module's `Init` method is treated like a constructor: its parameters are the module's dependencies and its results, minus a trailing `error`, are what it provides. There is no separate declaration to keep in sync:

```go compile=decl imports="context,github.com/Vilsol/lakta/pkg/lakta,github.com/hellofresh/health-go/v5"
type Client struct{}

func (c *Client) Ready(context.Context) error { return nil }

type Module struct{}

func (m *Module) Init(_ context.Context, h lakta.Optional[*health.Health]) (*Client, error) {
    c := &Client{}

    if registry, ok := h.Get(); ok {
        if err := registry.Register(health.Config{Name: "client", Check: c.Ready}); err != nil {
            return nil, err
        }
    }

    return c, nil
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

Rules:

- Return everything from `Init`, never register it in `Start` or `StartAsync`. Consumers are constructed during their own `Init`, before anything starts. If the value needs I/O to become usable (a connection, a handshake), return a handle that connects lazily and do the I/O in `Start`/`StartAsync`, as the pgx module does with its pool.
- The result type is the registered type. To provide an interface, declare the interface as the result type.
- A nil result is not registered, so `Init` can decline to provide a type. A dependent that requires it then fails startup.
- Values are registered under the module's instance name (`Name()`, else `default`).

`lakta.ProvideValue[T](ctx, value)` remains for types a signature cannot express, such as a type chosen by an option's type parameter. Call it during `Init` and list the type in `Provides()` so the runtime can order dependents:

```go compile=decl imports="context,reflect,github.com/Vilsol/lakta/pkg/lakta"
type Module struct {
    types    []reflect.Type
    register []func(ctx context.Context)
}

// Add makes the module provide a T built by build.
func Add[T any](m *Module, build func() T) {
    m.types = append(m.types, reflect.TypeFor[T]())
    m.register = append(m.register, func(ctx context.Context) {
        lakta.ProvideValue(ctx, build())
    })
}

func (m *Module) Init(ctx context.Context) error {
    for _, register := range m.register {
        register(ctx)
    }

    return nil
}

func (m *Module) Provides() []reflect.Type { return m.types }

func (m *Module) Shutdown(context.Context) error { return nil }
```

`ProvideValue` registers under the static type `T` and, inside `Init`, under the module's instance name. To register an interface, name it: `lakta.ProvideValue[client.Client](ctx, c)`. It panics if that instance already provides `T`.

The runtime does not call `Shutdown` on registered values. A module that owns a resource releases it in its own `Shutdown`.

To accept application constructors in a module option, see [Writing a Custom Module](/lakta/guides/custom-module/#accepting-application-constructors).
