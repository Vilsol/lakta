---
title: Module Lifecycle
description: How Lakta initializes, starts, and shuts down modules.
---

<svg viewBox="0 0 780 230" role="img" aria-label="Lifecycle: dependency sort, then sequential init, logger injection, concurrent start; SIGTERM or a start error triggers shutdown in reverse init order with a 30-second deadline." style="max-width: 100%; height: auto;">
  <defs>
    <marker id="lc-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
      <path d="M0 0 L10 5 L0 10 z" fill="var(--sl-color-gray-3)"/>
    </marker>
  </defs>
  <g stroke="var(--sl-color-gray-5)" fill="var(--sl-color-gray-6)">
    <rect x="8" y="24" width="132" height="60" rx="8"/>
    <rect x="168" y="24" width="126" height="60" rx="8"/>
    <rect x="322" y="24" width="134" height="60" rx="8"/>
    <rect x="484" y="24" width="150" height="60" rx="8"/>
    <rect x="662" y="24" width="110" height="60" rx="8"/>
  </g>
  <rect x="280" y="150" width="310" height="60" rx="8" fill="var(--sl-color-accent-low)" stroke="var(--sl-color-accent)"/>
  <g stroke="var(--sl-color-gray-3)" stroke-width="1.5" fill="none" marker-end="url(#lc-arrow)">
    <line x1="142" y1="54" x2="164" y2="54"/>
    <line x1="296" y1="54" x2="318" y2="54"/>
    <line x1="458" y1="54" x2="480" y2="54"/>
    <line x1="636" y1="54" x2="658" y2="54"/>
    <path d="M717 86 V180 H596"/>
  </g>
  <g font-size="13" font-weight="600" fill="var(--sl-color-white)" text-anchor="middle">
    <text x="74" y="50">Dependency sort</text>
    <text x="231" y="50">Init</text>
    <text x="389" y="50">Logger injection</text>
    <text x="559" y="50">Start · StartAsync</text>
    <text x="717" y="58">Running</text>
    <text x="435" y="176">Shutdown</text>
  </g>
  <g font-size="10.5" fill="var(--sl-color-gray-3)" text-anchor="middle">
    <text x="74" y="68">topological (Kahn)</text>
    <text x="231" y="68">sequential · dep order</text>
    <text x="389" y="68">slog → context</text>
    <text x="559" y="68">concurrent</text>
    <text x="435" y="194">reverse init order · 30s deadline</text>
  </g>
  <text x="704" y="136" font-size="11" fill="var(--sl-color-accent-high)" text-anchor="end">SIGTERM · SIGINT · start error</text>
</svg>

## Phases

### 1. Dependency sort

Before any `Init` runs, the runtime reads every module's `Init` signature: the parameters are the module's dependencies, the results are what it provides. It then topologically sorts the modules (Kahn's algorithm). Where the signatures leave a choice, modules keep their relative order.

If a module requires a type that no module provides, the runtime returns an error immediately — before any `Init` fires. This covers the parameters of constructors passed to `lakta.Provide` and to module options such as `grpcserver.WithService` and `fiberserver.WithRouter`. The same step rejects a dependency cycle, a module without an `Init` method, and two modules that provide the same type under the same instance name.

### 2. Init (sequential, dependency order)

Modules are initialized one at a time in the resolved order. By the time a module's `Init` runs, the modules it depends on have already run theirs.

```
[sorted] config → tint → slog → otel → ...
```

For each module the runtime:

1. calls `LoadConfig` if the module implements `Configurable` and its config block exists, then validates the resulting config (`required` and `enum` tags, `Validate()` methods). A module that reports `Enabled() == false` is not validated;
2. skips the module if it implements `Enabled()` and reports `false`. A disabled module is not initialized, started or shut down, and is reported with state `disabled`;
3. checks that every required dependency has actually been registered. If the providing module is disabled, returned nil for the type, or registers it later in `Start`, startup fails with an error naming both modules;
4. calls `Init` with its parameters resolved from DI and registers the results (minus a trailing `error`) under the module's instance name. A nil result is not registered.

A configuration problem in step 1 (an unknown key, a missing required value, a value outside its allowed set) does not end the pass at once. No further module is initialized, but the remaining modules still have their config loaded and validated, so startup fails with one error that lists every problem. See [Configuration](/lakta/core-concepts/configuration/#checks-at-startup).

### 3. Logger injection

After all inits succeed, the runtime retrieves `*slog.Logger` from DI and injects it into the context. All subsequent logging goes through this logger.

Hot-reload callbacks are also wired here for any `HotReloadable` modules. Only settings marked reloadable are applied by a reload; see [Reloadable settings](/lakta/core-concepts/configuration/#reloadable-settings).

### 4. StartAsync (concurrent)

All `AsyncModule` implementations run concurrently. Each must return quickly — spawn goroutines inside `StartAsync`. If any returns an error, shutdown begins.

When this phase succeeds the runtime closes the channel returned by `Runtime.Ready()`: every module is initialized and every async module has started. The channel stays open when boot fails. See [Runtime](/lakta/core-concepts/runtime/#readiness).

### 5. Start (concurrent)

All `SyncModule` implementations run concurrently and are expected to block until the context is cancelled (e.g. a gRPC or HTTP server's listen loop). If any returns an error, shutdown begins.

### 6. Shutdown

On `SIGTERM` or `SIGINT` the runtime first drains: readiness turns not-ready while every server keeps serving for the drain delay (5 seconds outside the `dev` and `test` profiles), so load balancers stop routing to the service before it stops listening. Then, as on any start error, the servers stop accepting and finish their in-flight requests, and the runtime calls every module's `Shutdown` in **reverse init order** with a 30-second deadline. See [deployment](/lakta/guides/deployment/).

---

## Automatic dependency ordering

A module's `Init` signature is its dependency declaration. There is nothing else to implement:

```go compile=decl imports="context,log/slog,github.com/Vilsol/lakta/pkg/lakta,github.com/jackc/pgx/v5/pgxpool"
type MyService struct{}

type MyModule struct{}

func (m *MyModule) Init(ctx context.Context, pool *pgxpool.Pool, logger lakta.Optional[*slog.Logger]) (*MyService, error) {
    return &MyService{}, nil
}

func (m *MyModule) Shutdown(context.Context) error { return nil }
```

- **Required** (`pool *pgxpool.Pool`) — must be provided by another module; startup fails if missing
- **Optional** (`lakta.Optional[*slog.Logger]`) — `logger.Get()` returns the value and whether anything provides it
- **Provided** (`*MyService`) — registered for other modules and constructors when `Init` returns

Modules whose signatures do not relate them keep their original order relative to each other. A cycle causes a startup error. See [Modules](/lakta/core-concepts/modules/) for the full contract.
