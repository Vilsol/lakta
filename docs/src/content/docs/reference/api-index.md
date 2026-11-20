---
title: API Index
description: Quick reference for key types, functions, and interfaces exported by Lakta.
---

<!--
apicheck:ignore — exported symbols intentionally omitted from this curated index.
cmd/apicheck (run in CI) fails when a tracked package exports a top-level symbol
that is neither documented below nor listed here. Add a new public symbol to a
table above, or to this list with a reason.

pkg/lakta: Provider, Dependent (advanced module-authoring interfaces for init ordering)
pkg/config: Apply, Config, NewConfig, NewDefaultConfig (low-level/boilerplate config-module internals)
-->


## pkg/lakta

| Symbol | Description |
|--------|-------------|
| `NewRuntime(modules ...Module) *Runtime` | Create and run the service |
| `Runtime.Run()` | Start the runtime, block until shutdown |
| `Runtime.Validate() error` | Pre-flight dependency-graph check (cycles, unmet declared deps); no side effects |
| `ErrUnmetDependency` | Sentinel for unmet declared required deps; match via `errors.Is` |
| `RuntimeInfo` | Live module-metadata registry the runtime provides in DI; read via `Snapshot()` |
| `RuntimeInfo.Snapshot() []ModuleInfo` | Deep-copied point-in-time view of module metadata/state |
| `ModuleInfo` | Per-module metadata: name, type, init order, provides/requires/optional, lifecycle, state, init duration |
| `LifecycleKind` | Module lifecycle class: `init`/`sync`/`async` |
| `ModuleState` | Furthest lifecycle stage: `pending`/`initialized`/`started`/`stopped`/`failed` |
| `Module` | Interface: `Init(ctx) error`, `Shutdown(ctx) error` |
| `SyncModule` | Adds `Start(ctx) error` |
| `AsyncModule` | Adds `StartAsync(ctx) error` |
| `Configurable` | Adds `ConfigPath() string`, `LoadConfig(*koanf.Koanf) error` |
| `NamedModule` | Adds `Name() string` |
| `NamedBase` | Embed to satisfy `NamedModule` |
| `NewNamedBase(name string) NamedBase` | Constructor for `NamedBase` |
| `SyncCtx` | Embed to get `RuntimeCtx() context.Context` in `Start` |
| `Provide(constructors ...any) Module` | Module that builds app values from constructor functions; parameters are resolved from DI by type and results (minus a trailing `error`) are registered |
| `Constructor` | A function whose parameters are resolved from DI when called (`Name`, `Dependencies`, `Provides`, `Call`, `Bind`) |
| `NewConstructor(fn any, supplied ...reflect.Type) Constructor` | Wrap a function as a `Constructor`; for module options that accept app functions. `supplied` lists parameter types the module passes to `Call` itself |
| `DependenciesOf(constructors ...Constructor) []reflect.Type` | Deduplicated, sorted parameter types, for a module's `Dependencies()` |
| `ProvideValue[T](ctx, value)` | Register a value in DI under type `T`; modules call it in `Init` |
| `Invoke[T](ctx) (T, error)` | Look up a value by type from the DI in the context (ad-hoc lookups; prefer constructor parameters) |
| `MustInvoke[T](ctx) T` | `Invoke` that panics when the value is missing |
| `ProvidedTypes(ctx) []reflect.Type` | Every type registered in the DI container, sorted by name |
| `NewContext(parent) context.Context` | Context carrying a fresh, empty DI container, for one-off commands and tests that run without a runtime |
| `JoinContext(base, request) (context.Context, context.CancelFunc)` | Request context extended with the runtime context's values and cancellation; for transport authors |
| `HasInjector(ctx) bool` | Report whether a context carries DI (guards optional DI access in bare test contexts) |
| `RenderWiringReport(info []ModuleInfo, prov map[string]string) string` | Render a `RuntimeInfo` snapshot as an aligned wiring table (boot debug log / `LAKTA_DEBUG_WIRING=1` dump) |
| `HotReloadable` | Adds `OnReload(*koanf.Koanf)`; wired by the runtime for config reloads |
| `ValidatableModule` | Adds `ValidateReload(*koanf.Koanf) error`; can veto a config hot-reload before it is committed |
| `Runtime.WithDescriber(fn Describer) *Runtime` | Set the renderer used when `LAKTA_DESCRIBE=config` |
| `Describer` | `func(w io.Writer, entries []DescribedConfig) error` describe-mode renderer, e.g. `reflectcfg.Describe` |
| `DescribedConfig` | One module's configuration (`Path`, `Value`) at its koanf path |
| `ConfigDescriber` | Adds `DescribeConfig(*koanf.Koanf) (any, error)`; reports effective config without initializing the module |
| `DescribeLoader` | Adds `LoadForDescribe() (*koanf.Koanf, error)`; loads config files only for describe mode |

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
| `Bind[T](path ...string) Module` | Bind a config sub-tree to a typed struct; adds as a module |
| `Get[T](ctx) *T` | Read the current bound value (atomic, zero-alloc) |
| `GetBinding[T](ctx) *Binding[T]` | Access the binding to register `OnChange` callbacks |
| `ModulePath(category, type, instance string) string` | Generate a `modules.<category>.<type>.<instance>` path |
| `UnmarshalKoanf[C](c *C, k *koanf.Koanf, path string) error` | Decode a config sub-tree into a typed struct (used in `LoadConfig`) |
| `Passthrough[T]` | `map[string]any` field type that captures extra keys for raw passthrough |
| `TLS` | Embeddable file-path TLS config (`cert_file`/`key_file`/`ca_file`/`client_ca_file`/`client_auth`); builds server/client `*tls.Config` |
| `Validatable` | Adds `Validate() error`; bound configs are validated on load/reload |
| `ReloadNotifier` | Subscribe to hot-reload events |
| `ReloadNotifier.OnReload(fn)` | Register a reload callback |
| `ReloadNotifier.OnValidate(fn)` | Register a validator that can veto a reload before commit |
| `ProvenanceEntry` | Per-key config origin (`file`/`env`/`flag`/`default`) from `Module.ProvenanceSnapshot()` |
| `Profile` | Active config profile, provided in DI (also `Module.Profile()`) |

## pkg/testkit

| Symbol | Description |
|--------|-------------|
| `NewHarness(t) *Harness` | DI-backed context for unit tests |
| `Harness.WithData(map) *Harness` | Seed koanf config from a map |
| `Harness.WithKoanf(*koanf.Koanf) *Harness` | Seed koanf config from a Koanf instance |
| `Harness.Ctx() context.Context` | Access the test context |
| `WithValue[T](h, v) *Harness` | Register a value in the harness's DI (free generic function) |
| `Harness.Notifier() *ReloadNotifier` | Shared reload notifier, for `FireReload` in tests |
| `NewRuntimeHarness(t, modules...) *RuntimeHarness` | Full runtime in goroutine |
| `RuntimeHarness.Shutdown()` | Gracefully stop the runtime |
| `NewMockModule() *MockModule` | Basic module mock |
| `NewMockSyncModule() *MockSyncModule` | SyncModule mock with `BlockStart chan` |
| `NewMockAsyncModule() *MockAsyncModule` | AsyncModule mock |
| `NewMockProviderModule() *MockProviderModule` | Module mock with configurable `Provides()`/`Dependencies()`; registers a zero value for each provided type in `Init` |
| `MapProvider` | `map[string]any` implementing `koanf.Provider` for seeding config |
| `WaitForAddr(t, m) net.Addr` | Block until a module reports its listen address |
| `NewSlice(t, modules...) *Slice` | Boot a subset of modules with mocked collaborators |
| `Slice.With(modules...) *Slice` | Append more modules under test |
| `Slice.WithConfig(map) *Slice` | Preset koanf config + `ReloadNotifier` |
| `Slice.WithTestLogger() *Slice` | Bridge slog records to `t.Log` |
| `Mock[T](s, v) *Slice` | Seed a double for a dependency no module in the slice provides, required or optional (free generic function) |
| `Slice.Validate() error` | Pre-boot check: unmet declared deps + mock/module collisions |
| `Slice.Start() *Slice` | Validate then boot the runtime with the pre-seeded DI context |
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
