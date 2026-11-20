---
title: Multi-instance Modules
description: What an instance name does, and which modules can run more than once in a runtime.
---

Most built-in modules take a `WithName` option. The name selects the config block an instance reads. It does not namespace what the instance registers in DI.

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

## DI is keyed by type

A value is registered under its Go type and nothing else. There is no lookup by instance name. Two consequences:

- Two instances that register **different** types coexist. In the example above one instance registers `paymentsv1.PaymentsClient` and the other `notifyv1.NotifierClient`; a constructor takes whichever it needs as a parameter.
- Two instances that register the **same** type cannot run in one runtime. The second instance's `Init` fails because the type is already registered, and startup stops.

| Module | Registers | Several instances |
|--------|-----------|-------------------|
| `grpc/server`, `http/connect` | nothing | Yes, each with its own port |
| `http/fiber` | a routes registry shared by all instances | Yes, each with its own port |
| `grpc/client` | the client types passed to `WithClient` | Yes, when every instance registers a different type |
| `db/drivers/pgx` | `*pgxpool.Pool`, `*sql.DB` | No |
| `http/connect/client` | `*connectclient.Client` | No |
| modules that register a fixed type (`health`, `otel`, `logging/slog`, `auth/verifier`, `workers/pool`, `workers/scheduler`, `workflows/temporal`, ...) | that type | No |

For a module limited to one instance, `WithName` is still useful: it lets the config block carry a meaningful name (`modules.db.pgx.main`).

## Two gRPC clients of the same service

To connect to two targets that serve the same gRPC service, give each instance its own type. `WithClient` registers whatever type its constructor returns:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/grpc/client,github.com/Vilsol/lakta/pkg/lakta,google.golang.org/grpc,google.golang.org/grpc/health/grpc_health_v1"
type PrimaryHealth interface{ grpc_health_v1.HealthClient }

type ReplicaHealth interface{ grpc_health_v1.HealthClient }

func newRuntime() *lakta.Runtime {
    return lakta.NewRuntime(
        grpcclient.NewModule(
            grpcclient.WithName("primary"),
            grpcclient.WithClient(func(conn grpc.ClientConnInterface) PrimaryHealth {
                return grpc_health_v1.NewHealthClient(conn)
            }),
        ),
        grpcclient.NewModule(
            grpcclient.WithName("replica"),
            grpcclient.WithClient(func(conn grpc.ClientConnInterface) ReplicaHealth {
                return grpc_health_v1.NewHealthClient(conn)
            }),
        ),
        lakta.Provide(NewChecker),
    )
}

type Checker struct {
    primary PrimaryHealth
    replica ReplicaHealth
}

func NewChecker(primary PrimaryHealth, replica ReplicaHealth) *Checker {
    return &Checker{primary: primary, replica: replica}
}
```

## Implementing NamedBase in custom modules

Embed `lakta.NamedBase` and build it from the configured name:

```go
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
```

`NamedBase` satisfies the `NamedModule` interface. A custom module follows the same rule as the built-in ones: if every instance registers the same type, only one instance can run. See [Writing a Custom Module](/lakta/guides/custom-module/).
