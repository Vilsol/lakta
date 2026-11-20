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

- types a module lists in its `Provides()`, such as `*slog.Logger`, `*koanf.Koanf`, `*pgxpool.Pool`, `*sql.DB`, `*health.Health`, or a Temporal `client.Client`;
- typed gRPC clients registered with `grpcclient.WithClient` (for example `v1.DataServiceClient`);
- results of constructors passed to `lakta.Provide`.

DI is keyed by the exact Go type. A constructor that returns `*Store` provides `*Store`, not the interfaces `*Store` implements; return the interface type from the constructor if that is what consumers ask for. Each type can be registered once: a second registration of the same type fails that module's `Init`.

## Missing dependencies

Before any module initializes, the runtime checks that every required type is declared by some module. If not, `Run` returns an error naming the module that needs the type and the type itself:

```
module *grpcserver.Module requires type *squirrel.StatementBuilderType but no module provides it: unmet module dependency
```

For `lakta.Provide` the error names the constructor instead:

```
constructor main.NewStore requires type *sql.DB but no module provides it: unmet module dependency
```

A second check runs just before each module's `Init`: a required type that another module declared but did not register during its own `Init` (for example because it is disabled by config) is reported with both modules:

```
module *grpcserver.Module requires client.Client, which *temporal.Module declares but did not provide during Init: unmet module dependency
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

`lakta.MustInvoke[T](ctx)` panics instead of returning an error.

Use these for optional dependencies and one-off lookups. For anything a handler needs on every request, prefer a constructor parameter: it is resolved once, it is checked at startup, and the type can be tested without a DI context.

## Without a runtime

`lakta.NewContext(parent)` returns a context with a fresh, empty DI container. Use it for one-off commands and tests that initialize modules by hand:

```go compile=stmt imports="context,github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/lakta,github.com/knadh/koanf/v2"
ctx := lakta.NewContext(context.Background())

if err := config.NewModule().Init(ctx); err != nil {
    panic(err)
}

k := lakta.MustInvoke[*koanf.Koanf](ctx)
_ = k
```

## Module authors

A module registers what it provides with `lakta.ProvideValue[T](ctx, value)` during `Init` and declares the same types in `Provides()`. What it reads from DI goes in `Dependencies()`:

```go compile=decl imports="context,reflect,github.com/Vilsol/lakta/pkg/lakta,github.com/knadh/koanf/v2"
type Client struct{}

type Module struct{}

func (m *Module) Init(ctx context.Context) error {
    lakta.ProvideValue(ctx, &Client{})
    return nil
}

func (m *Module) Shutdown(context.Context) error { return nil }

func (m *Module) Provides() []reflect.Type {
    return []reflect.Type{reflect.TypeFor[*Client]()}
}

func (m *Module) Dependencies() (required, optional []reflect.Type) {
    return nil, []reflect.Type{reflect.TypeFor[*koanf.Koanf]()}
}
```

Rules:

- Register everything in `Init`, never in `Start` or `StartAsync`. Consumers are constructed during their own `Init`, before anything starts. If the value needs I/O to become usable (a connection, a handshake), register a handle that connects lazily and do the I/O in `Start`/`StartAsync`, as the pgx module does with its pool.
- Declare every registered type in `Provides()`. The declarations are what the runtime sorts modules by; an undeclared type cannot be a required dependency of another module.
- `ProvideValue` registers under the static type `T`. To register an interface, name it: `lakta.ProvideValue[client.Client](ctx, c)`.

The runtime does not call `Shutdown` on registered values. A module that owns a resource releases it in its own `Shutdown`.

To accept application constructors in a module option, see [Writing a Custom Module](/lakta/guides/custom-module/#accepting-application-constructors).
