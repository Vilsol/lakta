---
title: Runtime
description: How NewRuntime orchestrates module lifecycle and signal handling.
---

`lakta.NewRuntime()` is the entry point for every Lakta service. It wires modules together and manages their full lifecycle.

## Creating a runtime

```go
if err := lakta.NewRuntime(module1, module2, module3, ...).Run(); err != nil {
    os.Exit(1)
}
```

`Run` installs signal handlers for `SIGTERM`/`SIGINT`, then delegates to `RunContext`. Pass your own context to `RunContext` directly if you need custom cancellation.

## What the runtime does

1. **Dependency sort** — reads each module's `Init` signature (parameters are its dependencies, results are what it provides) and topologically sorts the modules. Returns an error immediately if a required dependency has no provider, a cycle is detected, a module has no `Init` method, or two modules provide the same type under the same instance name.
2. **Init** — for each module in resolved order: calls `LoadConfig` and validates the config, skips the module if it implements `Enabled()` and reports `false`, checks that its required dependencies have actually been registered, then calls `Init` with its parameters resolved from DI and registers the results. After a configuration problem no further module is initialized, but every remaining module's config is still loaded and validated so all problems are reported together.
3. **Logger injection** — retrieves `*slog.Logger` from DI and injects it into context. Wires hot-reload callbacks for `HotReloadable` modules; after each reload the runtime logs, per module, which changed keys were applied and which take effect only after a restart (see [Reloadable settings](/lakta/core-concepts/configuration/#reloadable-settings)).
4. **StartAsync** — all `AsyncModule` implementations start concurrently and must return quickly.
5. **Start** — all `SyncModule` implementations start concurrently and block until shutdown.
6. **Shutdown** — on signal, when any `Start` returns, or on a start error, calls `Shutdown` on all initialized modules in reverse init order with a 30-second deadline.

## Readiness

`Runtime.Ready()` returns a channel that is closed after step 4, once every module is initialized and every async module has started, just before the sync modules start serving. Code that runs the runtime in a goroutine waits on it before using what the modules registered:

```go compile=stmt imports="context,github.com/Vilsol/lakta/pkg/lakta"
rt := lakta.NewRuntime( /* modules */ )

done := make(chan error, 1)
go func() { done <- rt.RunContext(context.Background()) }()

select {
case <-rt.Ready():
    // every module is initialized
case err := <-done:
    _ = err // boot failed
}
```

The channel stays open when boot fails; `Run` or `RunContext` returns the error instead, so select on both. It does not report that a server is listening or that health checks pass.

## Module ordering

You do not need to pass modules in dependency order. The runtime resolves order from each module's `Init` signature:

```go
// These can be in any order — the runtime sorts them
lakta.NewRuntime(
    lakta.Provide(NewRepo),  // func NewRepo(pool *pgxpool.Pool, log *slog.Logger) *Repo
    pgx.NewModule(...),      // Init returns *pgxpool.Pool and *sql.DB
    slog.NewModule(),        // Init takes an optional slog.Handler, returns *slog.Logger
    config.NewModule(...),   // Init returns *koanf.Koanf
    tint.NewModule(),        // Init returns slog.Handler
)
```

No module has to be listed first. Where the signatures allow more than one order, modules keep their relative position in the argument list. A module is ordered after the providers of its required parameters and of its `lakta.Optional[T]` and `lakta.Instances[T]` parameters; a module that loads configuration is ordered after the config module.

Constructors passed to `lakta.Provide`, and functions passed to options such as `grpcserver.WithService` or `fiberserver.WithRouter`, declare their parameter types the same way. See [Dependency Injection](/lakta/core-concepts/dependency-injection/).

## Startup checks

Dependencies are checked twice:

1. **Before any `Init`**, against the signatures. Every required type must be provided by some module in the list. `Runtime.Validate()` runs this check alone, without starting anything.
2. **Before each module's `Init`**, against what is actually registered. A required type can be declared and still be missing: its provider is disabled, returned nil for it, or registers it later than `Init`. The error names the provider and the reason.

## Disabled modules

A module that implements `Enabled() bool` (`lakta.Disableable`) and reports `false` after its config is loaded is skipped: no `Init`, `Start`, `StartAsync` or `Shutdown`. `RuntimeInfo` reports its state as `disabled` (`lakta.StateDisabled`). If another module requires a type the disabled module would have provided, startup fails at the second check.

## Error handling

| Situation | Behaviour |
|-----------|-----------|
| Required dep has no provider | Error before any `Init` fires |
| Module has no `Init` method | Error before any `Init` fires |
| Two modules provide the same type under the same instance name | Error before any `Init` fires, naming both modules |
| Required dep whose provider is disabled or did not register it during its `Init` | Error before the dependent module's `Init`; already-initialized modules shut down in reverse order |
| Dependency cycle detected | Error before any `Init` fires |
| Unknown config key, missing required value or invalid value | No further module is initialized; every module's config problems are returned in one error; already-initialized modules shut down in reverse order |
| Config section no module reads | Warning after all modules are initialized; an error with `config.WithStrict()` |
| `Init` returns error | Remaining modules not started; already-initialized modules shut down in reverse order |
| `StartAsync` returns error | Shutdown triggered for all initialized modules |
| `Start` returns error | Shutdown triggered for all initialized modules |
| `Shutdown` returns error | Logged; shutdown continues; first error returned to caller |

## Signal handling

`Run` handles `SIGTERM` and `SIGINT`. The first signal starts the [drain](/lakta/guides/deployment/): the service reports not-ready and keeps serving for the drain delay (5 seconds, 0 under the `dev` and `test` profiles), then stops accepting, lets in-flight requests finish and shuts modules down in reverse order within the 30-second deadline. A second signal during the drain delay skips the rest of it; the graceful shutdown that follows still runs.
