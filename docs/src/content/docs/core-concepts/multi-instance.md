---
title: Multi-instance Modules
description: How named module instances are registered in DI and how to pick one.
---

Most built-in modules take a `WithName` option. The name selects the config block an instance reads, and it is the name the instance's values are registered under in DI. Two instances of one module with different names run side by side in one runtime.

## What a name does

The instance name is the last segment of the module's config path, `modules.<category>.<type>.<instance>`. The default is `default`.

```go
lakta.NewRuntime(
    grpcclient.NewModule(grpcclient.WithName("payments"), grpcclient.WithClient(paymentsv1.NewPaymentsClient)),
    grpcclient.NewModule(grpcclient.WithName("notifications"), grpcclient.WithClient(notifyv1.NewNotifierClient)),
)
```

```yaml
modules:
  grpc:
    client:
      payments:
        target: "payments-svc:50051"
      notifications:
        target: "notifications-svc:50051"
```

The name is also reported in the runtime's module metadata (`RuntimeInfo`).

## Registration per instance

A value is registered under its Go type and the instance name of the module that provided it. The instance name is the module's `Name()`; a module without one, and every constructor passed to `lakta.Provide`, registers under `default` (`lakta.DefaultInstance`).

Two pgx modules named `primary` and `replica` therefore register two `*pgxpool.Pool` values, one per name, and both stay reachable.

## Asking for a type without a name

A plain constructor parameter, a plain module `Init` parameter and `lakta.Invoke[T]` name no instance. They resolve as follows:

1. Exactly one instance provides the type: that instance, whatever its name.
2. Several instances provide it: the one named `default`.
3. Several instances provide it and none is named `default`: an error that lists the instance names.

```
*pgxpool.Pool has several instances (primary, replica) and none is named "default"; ask for lakta.Instances[*pgxpool.Pool] and pick one by name
```

The runtime never picks one of several by position. The error is returned when the parameter is resolved, during the `Init` of the module that asks, and fails startup.

In the first example each client module registers a different type, so `paymentsv1.PaymentsClient` and `notifyv1.NotifierClient` are plain parameters. Rule 2 lets a service add a second instance later without touching existing code: leave the main instance unnamed and only the code that wants the other one asks for it by name.

## Picking an instance

Take `lakta.Instances[T]` as a parameter to get every instance of `T` by name:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/db/drivers/pgx,github.com/Vilsol/lakta/pkg/lakta,github.com/jackc/pgx/v5/pgxpool"
type Repo struct {
    primary *pgxpool.Pool
    replica *pgxpool.Pool
}

func NewRepo(pools lakta.Instances[*pgxpool.Pool]) (*Repo, error) {
    primary, err := pools.Get("primary")
    if err != nil {
        return nil, err
    }

    replica, err := pools.Get("replica")
    if err != nil {
        return nil, err
    }

    return &Repo{primary: primary, replica: replica}, nil
}

func newRuntime() *lakta.Runtime {
    return lakta.NewRuntime(
        config.NewModule(),
        pgx.NewModule(pgx.WithName("primary")),
        pgx.NewModule(pgx.WithName("replica")),
        lakta.Provide(NewRepo),
    )
}
```

```yaml
modules:
  db:
    pgx:
      primary:
        dsn: "postgres://app@db-primary:5432/app"
      replica:
        dsn: "postgres://app@db-replica:5432/app"
```

- `Get(name)` returns the instance, or an error that lists the names that exist: `no instance "replica" of *pgxpool.Pool (have: other, primary)`.
- `Names()` returns the registered instance names, sorted.

An `Instances[T]` parameter orders the constructor after every module that provides `T`, but it does not make `T` required: with no provider the constructor still runs and `Names()` is empty. Outside a constructor, `lakta.Invoke[lakta.Instances[T]](ctx)` returns the same value.

The same works for module `Init` parameters. `sql.NewModule(sql.WithName("replica"))` takes `lakta.Instances[*sql.DB]` and builds its statement builder from the `*sql.DB` named `replica`.

## Per-request lookup

`lakta.Instances[T]` builds a map each time it is resolved. Code that looks an instance up on every request uses `lakta.InvokeNamed[T](ctx, name)`, which allocates nothing. It returns the value and the name of the instance it resolved to:

```go compile=decl imports="context,github.com/Vilsol/lakta/pkg/lakta,github.com/jackc/pgx/v5/pgxpool"
func replicaPool(ctx context.Context) (*pgxpool.Pool, error) {
    pool, _, err := lakta.InvokeNamed[*pgxpool.Pool](ctx, "replica")
    return pool, err
}
```

An empty name resolves the way a plain parameter does, and the returned name tells the caller which instance that was. An unknown name returns an error that lists the existing names. `pgx.QNamed` is built on it.

## Same type, same name

Two modules that provide the same type under the same instance name are rejected before any `Init` runs, and by `Runtime.Validate()`. The error names both modules:

```
modules *pgx.Module and *pgx.Module both provide *pgxpool.Pool for instance "default"; give one of them a different instance name
```

This is what two unnamed pgx modules produce. It also covers two different modules whose `Init` returns the same type.

## Built-in modules

| Module | Registers | Notes |
|--------|-----------|-------|
| `db/drivers/pgx` | `*pgxpool.Pool`, `*sql.DB` | One pool per name. Health check is named `postgres-<instance>`. See [Database](/lakta/modules/database/) |
| `db/sql` | `*squirrel.StatementBuilderType` | `sql.WithName(name)` pairs it with the `*sql.DB` of the same name |
| `grpc/client` | the client types passed to `WithClient` | Instances that register the same client type are told apart by name |
| `http/fiber` | `*RoutesRegistry` | The first instance provides the registry and the others join it. Every instance declares it, so each fiber module needs its own name |
| `grpc/server`, `http/connect` | nothing | Each instance has its own config block and port |
| `workflows/temporal` | `client.Client` | Metrics carry a `lakta.instance` attribute; the health check is named `temporal-<instance>` |
| `auth/verifier`, `auth/spiffe`, `http/connect/client`, `cache/memory` | their registry, source or client | One value per name |

## Modules that own process-wide state

`otel` sets the global OpenTelemetry providers, propagator and error handler, and `logging/slog` calls `slog.SetDefault`. Both have a `global` config key (default `true`) and a `WithGlobal(bool)` option. With `global: false` an instance registers its values in DI and leaves the process-wide state alone.

Only one instance of each module may claim it. When two do, the second one's `Init` fails with an error that names both instances:

```
otel instances "default" and "audit" both claim the process-wide OpenTelemetry globals: set `global: false` (or WithGlobal(false)) on one of them
```

```yaml
modules:
  otel:
    otel:
      default: {}
      audit:
        global: false
```

## Two gRPC clients of the same service

Two client modules that connect to different targets of the same service register the same client type under their own names. Take `lakta.Instances` of the client interface:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/grpc/client,github.com/Vilsol/lakta/pkg/lakta,google.golang.org/grpc/health/grpc_health_v1"
type Checker struct {
    primary grpc_health_v1.HealthClient
    replica grpc_health_v1.HealthClient
}

func NewChecker(clients lakta.Instances[grpc_health_v1.HealthClient]) (*Checker, error) {
    primary, err := clients.Get("primary")
    if err != nil {
        return nil, err
    }

    replica, err := clients.Get("replica")
    if err != nil {
        return nil, err
    }

    return &Checker{primary: primary, replica: replica}, nil
}

func newRuntime() *lakta.Runtime {
    return lakta.NewRuntime(
        grpcclient.NewModule(grpcclient.WithName("primary"), grpcclient.WithClient(grpc_health_v1.NewHealthClient)),
        grpcclient.NewModule(grpcclient.WithName("replica"), grpcclient.WithClient(grpc_health_v1.NewHealthClient)),
        lakta.Provide(NewChecker),
    )
}
```

## Custom modules

A module built on `config.Base` takes its instance name from its config, and whatever its `Init` returns is registered under that name. What the module has to do itself to be safe for several instances is covered in [Writing a Custom Module](/lakta/guides/custom-module/#supporting-several-instances).
