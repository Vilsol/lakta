---
title: API Index
description: Quick reference for key types, functions, and interfaces exported by Lakta.
---

<!--
apicheck:ignore — exported symbols intentionally omitted from this curated index.
cmd/apicheck (run in CI) fails when a tracked package exports a top-level symbol
that is neither documented below nor listed here. Add a new public symbol to a
table above, or to this list with a reason.

pkg/config: Apply, Config, NewConfig, NewDefaultConfig (low-level/boilerplate config-module internals)
-->


## pkg/lakta

| Symbol | Description |
|--------|-------------|
| `NewRuntime(modules ...Module) *Runtime` | Create and run the service |
| `Runtime.Run()` | Start the runtime, block until shutdown. The first `SIGTERM`/`SIGINT` starts the shutdown, a second one skips the rest of the drain delay |
| `Lifecycle` | Whether the service is draining, provided in DI by the runtime before any `Init`; take `*lakta.Lifecycle` as a parameter |
| `Lifecycle.Draining() bool` | `true` from the shutdown signal on (also when the service stops because a sync module returned); readiness is built on it, liveness is not |
| `Lifecycle.DrainStarted() <-chan struct{}` | Closed when the service starts draining, for code that stops taking work ahead of its `Start` context being cancelled |
| `DrainDelay` | `time.Duration` the runtime reads from DI after `Init`: how long it keeps serving, reporting not ready, after a shutdown signal before it cancels the context `Start` runs under. The config module provides it; absent or zero means no delay |
| `Runtime.Ready() <-chan struct{}` | Closed once every module is initialized and every async module has started, just before sync modules start serving; stays open when boot fails |
| `Runtime.Validate() error` | Pre-flight dependency-graph check (cycles, unmet required deps, a module without `Init`, two modules providing one type under one instance name); no side effects |
| `ErrUnmetDependency` | Sentinel for unmet required deps; match via `errors.Is` |
| `RuntimeInfo` | Live module-metadata registry the runtime provides in DI; read via `Snapshot()` |
| `RuntimeInfo.Snapshot() []ModuleInfo` | Deep-copied point-in-time view of module metadata/state |
| `ModuleInfo` | Per-module metadata: name, type, init order, provides/requires/optional, lifecycle, state, init duration |
| `LifecycleKind` | Module lifecycle class: `init`/`sync`/`async` |
| `ModuleState` | Furthest lifecycle stage: `pending`/`initialized`/`started`/`stopped`/`failed`/`disabled` (`StateDisabled`) |
| `Module` | Interface: `Shutdown(ctx) error`. A module also has a method named `Init`, found by the runtime: its parameters are resolved from DI and its results (minus a trailing `error`) are registered under the module's instance name |
| `SyncModule` | Adds `Start(ctx) error` |
| `AsyncModule` | Adds `StartAsync(ctx) error` |
| `Configurable` | Adds `ConfigPath() string`, `LoadConfig(*koanf.Koanf) error` |
| `ConfigValidator` | Adds `ValidateConfig() error`; called after `LoadConfig` and before `Init` (not for disabled modules). The runtime reports every module's config problems together. `config.Base` supplies it |
| `StrictConfig` | `bool` the config module provides in DI under `config.WithStrict()`; when `true`, config sections no module reads fail startup instead of logging a warning |
| `Disableable` | Adds `Enabled() bool`; a module reporting `false` after its config is loaded is not initialized, started or shut down |
| `Provider` | Adds `Provides() []reflect.Type`, for provided types the `Init` signature cannot express |
| `Dependent` | Adds `Dependencies() (required, optional []reflect.Type)`, for dependencies the `Init` signature cannot express |
| `ConstructorHolder` | Adds `Constructors() []Constructor`; the runtime adds those constructors' dependencies to the module's own |
| `NamedModule` | Adds `Name() string`, the instance name the module's values are registered under (`DefaultInstance`, `"default"`, when absent or empty) |
| `NamedBase` | Embed to satisfy `NamedModule` in a module without configuration; configurable modules embed `config.Base` instead |
| `NewNamedBase(name string) NamedBase` | Constructor for `NamedBase` |
| `InstanceAttribute` | Telemetry attribute key (`lakta.instance`) modules put their instance name under on metrics and spans |
| `InitModule(ctx, m Module) error` | Run a module's `Init` the way the runtime does (config validated first, parameters from DI, results registered); for tests and one-off commands |
| `WiringOf(m Module) (Wiring, error)` | What a module provides and depends on, derived without initializing anything |
| `Wiring` | `Provides`, `Required`, `Optional` type lists returned by `WiringOf` |
| `SyncCtx` | Embed to get `RuntimeCtx() context.Context` in `Start`: the values of `Start`'s context (injector, logger) without its cancellation, for joining with request contexts |
| `Provide(constructors ...any) Module` | Module that builds app values from constructor functions; parameters are resolved from DI by type and results (minus a trailing `error`) are registered |
| `Constructor` | A function whose parameters are resolved from DI when called (`Name`, `Dependencies`, `OptionalDependencies`, `Provides`, `Call`, `Bind`) |
| `NewConstructor(fn any, supplied ...reflect.Type) Constructor` | Wrap a function as a `Constructor`; for module options that accept app functions. `supplied` lists parameter types the module passes to `Call` itself |
| `Optional[T]` | Parameter type for a dependency that may be absent; `Get() (T, bool)` |
| `Instances[T]` | Parameter type giving every instance of `T` by instance name; `Get(name) (T, error)`, `Names() []string` |
| `ProvideValue[T](ctx, value)` | Register a value in DI under type `T` for the module instance whose `Init` is running; for types an `Init` result cannot express |
| `Invoke[T](ctx) (T, error)` | Look up a value by type from the DI in the context: the only instance, else the one named `default` (ad-hoc lookups; prefer constructor parameters) |
| `MustInvoke[T](ctx) T` | `Invoke` that panics when the value is missing |
| `InvokeNamed[T](ctx, name string) (T, string, error)` | Look up the `T` of one instance without allocating; returns the resolved instance name. An empty name resolves like `Invoke` |
| `ProvidedTypes(ctx) []reflect.Type` | Every type registered in the DI container, sorted by name |
| `NewContext(parent) context.Context` | Context carrying a fresh, empty DI container, for one-off commands and tests that run without a runtime |
| `JoinContext(base, request) (context.Context, context.CancelFunc)` | Request context extended with the runtime context's values and cancellation; for transport authors |
| `HasInjector(ctx) bool` | Report whether a context carries DI (guards optional DI access in bare test contexts) |
| `RenderWiringReport(info []ModuleInfo, prov map[string]string) string` | Render a `RuntimeInfo` snapshot as an aligned wiring table (boot debug log / `LAKTA_DEBUG_WIRING=1` dump) |
| `Slot` | A position in a server's [request pipeline](/lakta/core-concepts/pipeline/). Constants, outer to inner: `SlotTelemetry`, `SlotRequestID`, `SlotAccessLog`, `SlotErrorBoundary`, `SlotRecovery`, `SlotLimits`, `SlotDeadline`, `SlotAuth`, `SlotAuthz`, `SlotValidate`, `SlotUser`. The server modules re-export them |
| `Slots` | A server pipeline: per slot, an ordered list of constructors. `SetDefault` seeds a transport's built-ins, `Append` adds after them, `Replace` discards defaults and earlier entries (with nothing, the slot is empty), `Require` makes `Build` fail naming a slot that ends up empty; `At`, `Constructors`, `Required` and `Build(ctx, supplied...) ([]SlotValue, error)` are for transport authors |
| `MapConstructor[T, U](c Constructor, fn func(T) (U, error)) Constructor` | A constructor with `c`'s name and dependencies that yields `fn` applied to `c`'s result; for an option that takes "a T or a constructor of T" and has to turn the T into what its module runs |
| `SlotValue` | One built pipeline entry: its `Slot` and the `Value` its constructor returned |
| `RequestID(ctx) string` | The request ID the transport's `SlotRequestID` put on the context, empty outside a request. The same call on Fiber, gRPC and Connect |
| `WithRequestID(ctx, id string) context.Context` | Put a request ID on the context, on its logger as `request_id` and on the current span as `RequestIDAttribute`; for a custom `SlotRequestID` entry or a non-request entry point (job, consumer) |
| `RequestIDAttribute` | The span attribute key the request ID is recorded under, `lakta.request_id` |
| `Outcome` | What a request was answered and why: `Code`, the canonical code the caller was told (empty for a success), and `Err`, the error the handler returned before it was rendered |
| `WithOutcome(ctx) (context.Context, *Outcome)` | Give the request an `Outcome` for slots further in to report to; the built-in telemetry does it, and a custom `SlotTelemetry` entry that wants the answer calls it |
| `ReportOutcome(ctx, code string, err error)` | Record what the request is being answered; for a custom `SlotErrorBoundary` entry, so the [telemetry](/lakta/reference/telemetry/) of the request carries the answer. Does nothing when no slot asked |
| `NewRequestID() string` | A new request ID (UUIDv7), accepted by every server transport when forwarded |
| `SlotKind`, `SlotsOf[S]`, `SlotValueOf[S]` | The generic pipeline behind `Slots` (`SlotsOf[Slot]`) and `ClientSlots` (`SlotsOf[ClientSlot]`), for a module that defines a pipeline of its own kind |
| `ClientSlot` | A position in a client's [call pipeline](/lakta/core-concepts/pipeline/#outbound-calls). Constants, outer to inner: `ClientSlotTelemetry`, `ClientSlotRequestID`, `ClientSlotErrorMapping`, `ClientSlotResilience`, `ClientSlotDeadline`, `ClientSlotAuth`, `ClientSlotUser` |
| `ClientSlots`, `ClientSlotValue` | A client pipeline and one built entry of it; same methods as `Slots` |
| `Task` | What a background task is to the middleware around it: `Kind` (`TaskJob`, `TaskPool`, `TaskEvent`, `TaskActivity`), `Name`, `Instance` |
| `TaskMiddleware` | `func(ctx, task Task, next func(context.Context) error) error`: wraps a [background task](/lakta/core-concepts/pipeline/#background-tasks) in any module that runs them |
| `TaskRunner` | Runs tasks through a pipeline: `Run(ctx, task, fn) error`, and `RunGuarded`, which also catches a panic that escaped the recovery slot (for modules running tasks on their own goroutines). The zero value runs them bare |
| `NewTaskRunner(mw ...TaskMiddleware) TaskRunner` | A runner applying the middleware outer to inner |
| `BuildTaskRunner(ctx, slots Slots, supplied ...any) (TaskRunner, error)` | Build a `Slots` pipeline whose entries are `TaskMiddleware` into a runner; for module authors |
| `DefaultTaskSlots() Slots` | The pipeline task-running modules start from: request ID, failure log, panic recovery |
| `DefaultTaskRunner() TaskRunner` | The same three built-ins, built, for a task-running type constructed outside a module |
| `TaskRequestID() TaskMiddleware` | Keep the request ID of whatever started the task, or generate one |
| `TaskRecovery() TaskMiddleware` | Turn a panic in the task into an error |
| `TaskFailureLog() TaskMiddleware` | Log a failed or panicked task with its cause (`task failed`, `task panicked`) and pass the error on |
| `TaskLog() TaskMiddleware` | Log each finished task: `kind`, `task`, `code`, `duration_ms` |
| `TaskDeadline(d time.Duration) TaskMiddleware` | Cancel the task's context after `d`; nil when `d` is not positive |
| `ConstructorFor[T](option string, v any) Constructor` | Turn `v` into a `Constructor` producing a `T`: `v` is a ready `T` (anything convertible to it) or a constructor function whose first result converts to `T`. Panics on any other shape, naming `option`; a nil `v` yields a constructor of nothing |
| `As[T](value any) (T, bool)` | Convert a built slot value to `T`, for values produced through `ConstructorFor[T]` |
| `HotReloadable` | Adds `OnReload(*koanf.Koanf)`; wired by the runtime for config reloads |
| `ValidatableModule` | Adds `ValidateReload(*koanf.Koanf) error`; can veto a config hot-reload before it is committed |
| `Runtime.WithDescriber(fn Describer) *Runtime` | Set the renderer used when `LAKTA_DESCRIBE=config` |
| `Describer` | `func(w io.Writer, entries []DescribedConfig) error` describe-mode renderer, e.g. `reflectcfg.Describe` |
| `DescribedConfig` | One module's configuration at its koanf path: `Path`, the effective `Value`, the code-level `Default` (nil without a `ConfigDefaulter`) and the `Origins` of the loaded keys (nil without an `OriginDescriber`) |
| `ConfigDescriber` | Adds `DescribeConfig(*koanf.Koanf) (any, error)`; reports effective config without initializing the module |
| `ConfigDefaulter` | Adds `DefaultConfig() any`; reports the config as set in code, before any configuration source (`config.Base` supplies it) |
| `DescribeLoader` | Adds `LoadForDescribe() (*koanf.Koanf, error)`; loads config files only for describe mode |
| `OriginDescriber` | Adds `DescribeOrigins() (map[string]string, error)` to a `DescribeLoader`; names the source of every key it loads (the config module implements it) |
| `ConfigChangeReporter` | Adds `ConfigChanges(previous, current *koanf.Koanf) []ConfigChange`; lets the runtime log on each hot reload what was applied and what needs a restart (`config.Base` supplies it) |
| `ConfigChange` | One changed config key (`Key`) and whether its field is tagged `reload:"true"` (`Reloadable`) |

## pkg/config

| Symbol | Description |
|--------|-------------|
| `NewModule(opts ...Option) *Module` | Config module |
| `WithConfigDirs(dirs ...string) Option` | Set search directories for config files |
| `WithConfigName(name string) Option` | Set config file base name (default: `"lakta"`) |
| `WithArgs(args []string) Option` | Enable CLI flag overrides (`os.Args[1:]`) |
| `WithEnvPrefix(prefix string) Option` | Set env var prefix (default: `"LAKTA_"`) |
| `WithProfile(name string) Option` | Overlay `lakta.<name>.<ext>` on the base config (default: `LAKTA_PROFILE`) |
| `WithDebounceDelay(d time.Duration) Option` | Debounce window for fsnotify hot-reload events |
| `WithValues(values map[string]any) Option` | Programmatic overrides by dotted koanf path; beat files/env/flags and survive reloads |
| `WithStrict() Option` | Make config sections no module in the service reads a startup error instead of a warning |
| `WithDrainDelay(d time.Duration) Option` | Set the shutdown drain delay in code (default `5s`, `0` under the `dev` and `test` profiles); the `modules.config.config.default.drain_delay` key overrides it |
| `Bind[T](path ...string) Module` | Bind a config sub-tree to a typed struct; adds as a module |
| `Get[T](ctx) *T` | Read the current bound value (atomic, zero-alloc) |
| `GetBinding[T](ctx) *Binding[T]` | Access the binding to register `OnChange` callbacks |
| `ModulePath(category, type, instance string) string` | Generate a `modules.<category>.<type>.<instance>` path |
| `Base[C]` | Embed in a configurable module to get `Name()`, `ConfigPath()`, `LoadConfig()`, `ValidateConfig()`, `DescribeConfig()`, `DefaultConfig()`, `CodeConfig()` (the code-set config with its static type, the starting point for rebuilding config in `OnReload`) and `ConfigChanges()` |
| `NewBase[C](category, moduleType, name string, cfg *C) Base[C]` | Bind a module instance to `modules.<category>.<moduleType>.<name>` and to the config struct loaded from it |
| `UnmarshalKoanf[C](c *C, k *koanf.Koanf, path string) error` | Decode a config sub-tree into a typed struct (what `Base.LoadConfig` calls); a key the struct has no field for is an error naming the key and the closest valid one |
| `Validate(cfg any, path string) error` | Check a config struct against its `required`/`enum` tags and the `Validate()` methods of it and its nested structs (what `Base.ValidateConfig` calls); reports every problem, prefixed with `path` |
| `Native[T]` | Config field type for a module's [`native` block](/lakta/core-concepts/configuration/#the-native-block): sets the plain-data fields of the library struct `T` by the snake_case name of the Go field. `Apply(dst *T)` sets the fields that have a key set and leaves the rest; `Values()` returns the keys that are set |
| `NewNative[T](defaults T) Native[T]` | A block with the non-zero plain-data fields of `defaults` set: the module's defaults for the library, for `NewDefaultConfig` |
| `NativeKey` | The config key and struct tag of a native block (`"native"`) |
| `CheckNative(cfg any) error` | Report mistakes in a config's native blocks: a block outside the `native` key, a `native` tag naming a library field that does not exist, a default set for a reserved field. Call it from a module test with the default config |
| `NativeSpecs(root reflect.Type) []NativeSpec` | List the native blocks a config struct declares, without the library fields it reserves; for documentation tools |
| `NativeSpec` | One native block: its `Key` (`native`, or `native.<part>`), the library struct `Target` and the `Fields` it accepts |
| `NativeField` | One key of a native block: the config `Key`, the Go field `Name`, the struct that declares it (`Owner`), its `Type`, and the `Fields` of a nested struct |
| `TLS` | Embeddable file-path TLS config (`cert_file`/`key_file`/`ca_file`/`client_ca_file`/`client_auth`); builds server/client `*tls.Config`. Validated: `cert_file` and `key_file` are set together, `client_auth` is one of `none`, `request`, `require`, `verify`, `require_and_verify`, and client-certificate settings need a server certificate |
| `Validatable` | Adds `Validate() error`; implemented by config structs (and nested ones) for rules tags cannot express. Bound configs are validated on load/reload |
| `ReloadNotifier` | Subscribe to hot-reload events |
| `ReloadNotifier.OnReload(fn)` | Register a reload callback |
| `ReloadNotifier.OnValidate(fn)` | Register a validator that can veto a reload before commit |
| `ProvenanceEntry` | Per-key config origin (`file`/`env`/`flag`/`override`/`default`) from `Module.ProvenanceSnapshot()` |
| `Profile` | Active config profile, provided in DI (also `Module.Profile()`) |

## pkg/errors

| Symbol | Description |
|--------|-------------|
| `AppError` | An outcome the caller should see: a canonical `Code` with fixed HTTP and gRPC statuses, message, reason, domain, metadata and field violations. The one way application code says what to tell a caller; see [Error Handling](/lakta/modules/errors/) |
| `FromError(err error) *AppError` | What a caller is told about `err`: an `*AppError` in the chain, else a `*DownstreamError` as `UNAVAILABLE` or `INTERNAL`, else a context deadline or cancellation, else `INTERNAL` (an oops error included) |
| `AppError.Is(target error) bool` | `errors.Is` support: matches an `AppError` with the same code and reason, so a shared package-level error still matches its enriched copies |
| `CodeOf(err error) Code` | The code `FromError` would answer with; `""` for nil |
| `AppError.WithReason`, `WithDomain`, `WithMeta`, `WithField`, `WithCause` | Builders; each returns a copy, so a package-level `AppError` is safe to share |
| `AppError.Wire() *AppError` | The error as it may be sent: an internal error becomes an opaque `INTERNAL` with no message, reason, domain, metadata or fields |
| `DownstreamError` | The failure of a call to another service, carrying the callee's code, reason, domain, message, metadata and field violations as data; returned by the client modules |
| `Downstream(code Code, cause error) *DownstreamError` | Build one; for client module authors |
| `DownstreamCode(err error) Code` | The code the callee answered, or `""` when `err` is not a downstream failure |
| `Forward(err error) error` | Make a downstream failure this service's own answer; any other error unchanged |
| `CodeFromGRPC(code codes.Code) Code` | The canonical code for a gRPC status code |
| `CodeFromHTTP(status int) Code` | The canonical code for an HTTP status: `""` below 400, the status's own code where it has one, otherwise `INVALID_ARGUMENT` for a 4xx and `INTERNAL` for a 5xx |
| `Code.ServerFault() bool` | Whether the code blames the service and not its caller: the codes answered with an HTTP status of 500 or above. Telemetry marks a server span failed for these only |
| `Mapper` | `func(err error) (*AppError, bool)`: recognises an error that did not originate in the app and says which `AppError` it stands for |
| `Mappers` | The list of `Mapper`s every transport's error boundary consults before falling back to `INTERNAL`; provide a `*Mappers` through DI |
| `NewMappers(fns ...Mapper) *Mappers` | Build a list consulted in the order given |
| `Mappers.FromError(err error) *AppError` | `FromError` with the mappers applied first; safe on a nil `*Mappers` |

## pkg/testkit

| Symbol | Description |
|--------|-------------|
| `NewHarness(t) *Harness` | DI-backed context for unit tests |
| `Harness.WithData(map) *Harness` | Seed koanf config from a map |
| `Harness.WithKoanf(*koanf.Koanf) *Harness` | Seed koanf config from a Koanf instance |
| `Harness.Ctx() context.Context` | Access the test context |
| `WithValue[T](h, v) *Harness` | Register a value in the harness's DI (free generic function) |
| `Harness.Notifier() *ReloadNotifier` | Shared reload notifier, for `FireReload` in tests |
| `NewRuntimeHarness(t, modules...) *RuntimeHarness` | Full runtime in goroutine; returns once the runtime is ready or boot has failed |
| `RuntimeHarness.Shutdown()` | Gracefully stop the runtime |
| `NewMockModule() *MockModule` | Basic module mock |
| `NewMockSyncModule() *MockSyncModule` | SyncModule mock with `BlockStart chan` |
| `NewMockAsyncModule() *MockAsyncModule` | AsyncModule mock |
| `NewMockProviderModule() *MockProviderModule` | Module mock with configurable `Provides()`/`Dependencies()`; registers a zero value for each provided type in `Init` |
| `MapProvider` | `map[string]any` implementing `koanf.Provider` for seeding config |
| `WaitForAddr(t, m) net.Addr` | Block until a module reports its listen address |
| `WaitForClosed(t, addr net.Addr)` | Block until nothing accepts connections on the address: the moment a stopping server closes its listener |
| `WithDrainDelay(d time.Duration) lakta.Module` | Module that provides the runtime's drain delay as the config module does; a harness runtime has none, so its `Shutdown` stops everything at once |
| `NewSlice(t, modules...) *Slice` | Boot a subset of modules with mocked collaborators |
| `Slice.With(modules...) *Slice` | Append more modules under test |
| `Slice.WithConfig(map) *Slice` | Preset koanf config + `ReloadNotifier` |
| `Slice.WithTestLogger() *Slice` | Bridge slog records to `t.Log` |
| `Mock[T](s, v) *Slice` | Seed a double for a dependency no module in the slice provides, required or optional (free generic function) |
| `Slice.Validate() error` | Pre-boot check: unmet required deps (from `lakta.WiringOf`) + mock/module collisions |
| `Slice.Start() *Slice` | Validate then boot the runtime with the pre-seeded DI context; returns once the runtime is ready or boot has failed |
| `Slice.Shutdown() error` | Gracefully stop the sliced runtime |
| `Get[T](s) T` | Look up `T` in the slice's DI or `t.Fatal` (free generic function) |
| `Slice.Ctx() context.Context` | Context carrying the slice's DI |
| `Slice.Provided() []string` | Names of the types registered in the slice's DI |
| `Slice.Notifier() *ReloadNotifier` | Shared reload notifier, for `FireReload` in tests |
| `NewJWKS(t) *JWKS` | In-process OIDC issuer (per-realm discovery, RS256 `/jwks`); stops when the test ends |
| `JWKS.Sign(claims, opts...) string` | Sign a token; `IssuerURL(realm)`/`JWKSURL()` for wiring, `SetAvailable(bool)` to simulate outages |
| `TokenOption` | Adjusts the claims of a token built by `JWKS.Sign` |
| `WithExpiresIn(d time.Duration) TokenOption` | Set `exp` relative to now; negative values produce expired tokens |

## pkg/logging/slox

Lakta uses `github.com/Vilsol/slox` (external package):

| Symbol | Description |
|--------|-------------|
| `slox.Info(ctx, msg, attrs...)` | Log at Info level |
| `slox.Debug(ctx, msg, attrs...)` | Log at Debug level |
| `slox.Warn(ctx, msg, attrs...)` | Log at Warn level |
| `slox.Error(ctx, msg, attrs...)` | Log at Error level |
| `slox.FromContext(ctx) *slog.Logger` | Extract logger from context |
| `slox.WithContext(ctx, logger) context.Context` | Inject logger into context |

## API changes since the last release

`api-changes.txt` at the repository root lists every incompatible change to the exported Go API of each module since that module's latest release tag: removed symbols, changed signatures and types, methods added to interfaces, removed packages. A module that was never tagged is listed as new. Compatible additions are left out. It is the raw list behind the breaking changes of the next release notes.

The file is generated and committed. After changing an exported API, regenerate it and commit it with the change:

```sh
mise run apidiff
```

CI runs `mise run apidiff-check`, which regenerates the file and fails when the committed one differs, so a breaking change merges only together with a line a reviewer has seen. The comparison reads the release tags of the local clone (`git fetch --tags`). Once a release is tagged, regenerate the file again: it then lists nothing.

The classification is that of `golang.org/x/exp/apidiff`, which compares types and signatures. A change of behaviour, of a default, or of a struct tag (a renamed `koanf` key) is not in the file.
