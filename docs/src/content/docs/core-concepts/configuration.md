---
title: Configuration
description: The koanf-based config system — files, env vars, CLI flags, hot-reload, and struct binding.
---

Lakta uses [`github.com/knadh/koanf/v2`](https://github.com/knadh/koanf) for configuration. The config module loads values from multiple sources, merges them in priority order, and provides the result to the rest of the application via DI.

## Setup

```go compile imports="os,github.com/Vilsol/lakta/pkg/config"
config.NewModule(
    config.WithConfigDirs(".", "./config"),
    config.WithArgs(os.Args[1:]),
)
```

The config module's `Init` returns `*koanf.Koanf` and `config.ReloadNotifier`, so the runtime automatically initializes it before any module that depends on those types, and before every module that loads configuration. Placing it first in `NewRuntime` is conventional but not required.

It registers two types in DI:
- `*koanf.Koanf` — the merged configuration tree
- `config.ReloadNotifier` — used to subscribe to hot-reload events

## Sources (lowest → highest priority)

```
NewDefaultConfig()  <  code options  <  base config files  <  profile files
                    <  environment variables  <  CLI flags  <  config.WithValues
```

A module's settings start from its `NewDefaultConfig()`, then the options passed to `NewModule` are applied, then the module's config block is loaded on top. Configuration therefore overrides what code sets: a value set in an option is a default for that service, not a fixed value.

```go compile imports="github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/lakta"
lakta.NewRuntime(
    config.NewModule(),
    grpcserver.NewModule(func(c *grpcserver.Config) {
        c.Port = 9000 // used unless a config file, env var or flag sets port
    }),
)
```

Every module's `Option` is a `func(*Config)`, so a field is set in a function literal as above. Named `WithXxx` options exist only for what configuration cannot express: the instance name, routers, services, interceptors, credentials, TLS providers and similar. Those code-only values have no config key and cannot be overridden from configuration.

How a later source combines with an earlier one:

- A scalar replaces the earlier value.
- A map is merged by key: keys only the earlier source has are kept.
- A list replaces the earlier list. One exception: when a list of blocks set in code is overridden by configuration, entries are matched by position, and a field the config entry leaves out keeps the code value.

`config.WithValues` is applied last and is meant for values known only at runtime, such as a port picked by a test.

### Defaults

`NewDefaultConfig()` is the only place a module's defaults are defined, and the generated reference on each module page shows exactly those values. A module does not substitute another value later: `0` or an empty string in configuration means zero or empty. Where zero is not usable (a buffer size, a pool size, a keepalive interval) it is rejected by [validation](#invalid-values) instead of being replaced.

The entries of a map or list of blocks (a verifier issuer, a worker pool, a policy's `rate_limit`) are the exception. They do not exist until configuration names them, so `NewDefaultConfig()` cannot hold their defaults; a setting such an entry leaves out gets its default when the module uses the entry, for example `1m` for an issuer's `clock_skew`. The module pages state these.

### Config files

By default the module searches for a file named `lakta` with any supported extension (`.yaml`, `.yml`, `.json`, `.toml`) in the directories passed to `WithConfigDirs`. Files from all directories are loaded and merged.

```go compile imports="github.com/Vilsol/lakta/pkg/config"
config.NewModule(
    config.WithConfigDirs(".", "./config", "/etc/myapp"),
    config.WithConfigName("myapp"), // default: "lakta"
)
```

Multiple files are merged left-to-right — later files override earlier ones, so a directory listed later in `WithConfigDirs` wins. Use this for a base config plus environment-specific overrides:

```yaml
# ./lakta.yaml — base (first directory)
modules:
  grpc:
    server:
      default:
        port: 50051

# ./config/lakta.yaml — override (later directory)
modules:
  grpc:
    server:
      default:
        port: 9090
```

A profile (`LAKTA_PROFILE=prod` or `config.WithProfile("prod")`) adds `lakta.prod.<ext>` from each directory, loaded right after that directory's base file so its keys win over it.

### Environment variables

Variables prefixed with `LAKTA_` map to dot-notation config keys. The prefix is stripped, everything is lowercased, and **a double underscore (`__`) separates path segments while a single underscore (`_`) is literal**. The double-underscore rule keeps `snake_case` config keys intact:

```
LAKTA_MODULES__GRPC__SERVER__DEFAULT__PORT=9090
  → modules.grpc.server.default.port

LAKTA_MODULES__DB__PGX__DEFAULT__MAX_OPEN_CONNS=50
  → modules.db.pgx.default.max_open_conns
```

A single underscore between every segment (e.g. `LAKTA_MODULES_GRPC_...`) would be ambiguous — it could not distinguish a path boundary from the underscore inside `max_open_conns`. The double-underscore convention removes that ambiguity.

Override the prefix:

```go compile imports="github.com/Vilsol/lakta/pkg/config"
config.WithEnvPrefix("MYAPP_")
```

### CLI flags

Pass `os.Args[1:]` to enable `--key=value` overrides:

```go compile imports="os,github.com/Vilsol/lakta/pkg/config"
config.WithArgs(os.Args[1:])
```

CLI flags are matched against keys already present in koanf (from files and env vars):

```bash
./myapp --modules.grpc.server.default.port=9090
./myapp --app.debug=true
```

## Key naming convention

All module config lives under `modules.<category>.<type>.<instance>`:

```yaml
modules:
  grpc:
    server:
      default:
        host: "0.0.0.0"
        port: 50051
      internal:
        host: "127.0.0.1"
        port: 50052
    client:
      data:
        target: "data-service:50051"
  db:
    pgx:
      main:
        dsn: "postgres://localhost/mydb"
```

Use `config.ModulePath` to generate paths consistently in code:

```go compile imports="github.com/Vilsol/lakta/pkg/config"
config.ModulePath(config.CategoryGRPC, "server", "default")   // "modules.grpc.server.default"
config.ModulePath(config.CategoryGRPC, "server", "internal")  // "modules.grpc.server.internal"
config.ModulePath(config.CategoryDB,   "pgx",    "main")      // "modules.db.pgx.main"
```

### The config module's own section

The config module reads one setting of its own, under the same convention. It has a single instance, so its section is always `modules.config.config.default`:

```yaml
modules:
  config:
    config:
      default:
        drain_delay: 5s
```

| Key | Default | Meaning |
|-----|---------|---------|
| `drain_delay` | `5s`; `0` under the `dev` and `test` profiles | How long the service keeps serving after a shutdown signal while its readiness checks report not ready, before its servers stop accepting. See [Graceful shutdown](/lakta/guides/deployment/#graceful-shutdown). |

The environment variable is `LAKTA_MODULES__CONFIG__CONFIG__DEFAULT__DRAIN_DELAY`, and `config.WithDrainDelay(d)` sets it in code, as a default that configuration overrides. A value from either applies under every profile; only the built-in default depends on the profile. A negative value and a mistyped key in the section are startup errors, as in any module's section.

The module hands the result to the runtime through DI, as a `lakta.DrainDelay`. A runtime without a config module has no drain delay. The value is read once at startup: changing it in a config file is reported on reload as needing a restart.

Everything else about the config module (directories, file name, environment prefix, profile) decides how configuration is found, so it can only be set in code.

## Checks at startup

Configuration is checked before the modules that use it are initialized. A service with a configuration mistake does not start.

### Unknown keys

Loading is strict. A key in a module's block that the module's config struct has no field for is an error that names the key and, when one is close, the key that was probably meant:

```
unknown config key modules.grpc.server.default.prot (did you mean "port"?)
```

This applies at every depth of the block, to every source (a mistyped environment variable or flag is reported the same way), and to structs bound with `config.Bind`.

### Invalid values

After a module's block is loaded, its config is validated:

- a field tagged `required:"true"` must not be its zero value;
- a field tagged `enum:"a,b,c"` must hold one of the listed values, unless it is empty;
- a config struct, or a struct nested in it (including the entries of a map or list of blocks), may implement `Validate() error` for rules tags cannot express, such as ranges or "required when enabled".

An `enum` value is matched in any case when the block is loaded and stored in the listed spelling, so `LAKTA_MODULES__LOGGING__SLOG__DEFAULT__LEVEL=INFO` loads as `info`. A value that matches none of the listed ones in any case is an error.

Validation runs on the final values, whatever source they came from, so a value set in a code option is checked too. A module that is [disabled by configuration](/lakta/core-concepts/modules/#disableable) is not validated. The generated reference on each module page marks required keys and lists allowed values.

### How problems are reported

The runtime does not stop at the first problem. When a module's config fails to load or validate, no further module is initialized, but the remaining modules still have their config loaded and checked. `Run` then returns one error listing every problem, each with its full key:

```
invalid configuration: invalid config for module *grpcserver.Module: unknown config key modules.grpc.server.default.prot (did you mean "port"?)
invalid config for module *pgx.Module: invalid config: modules.db.pgx.default.log_level must be one of trace, debug, info, warn, warning, error, none, got "verbose"
modules.db.pgx.default: max_open_conns must be at least 1, got 0
invalid config for module *temporal.Module: invalid config: modules.workflows.temporal.default: task_queue is required while the worker is enabled
```

Modules initialized before the first problem was found are shut down again.

### Sections no module reads

A block that sits next to a module's block but belongs to no module in the service is not an unknown key of any module, so strict loading does not catch it. It is usually a mistyped category, type or instance name, which would otherwise leave the intended module running on its defaults. After all modules are initialized the runtime logs one warning, `config sections no module in this service reads; check for a mistyped category, type or instance name`, with a `sections` attribute that lists each such section and what the service does read at that level:

```
modules.grpc.servre (this service reads: server)
```

It is a warning by default because several services may share one config file, and each of them then sees the others' blocks. When a service has its own config, make it an error with `config.WithStrict()`:

```go compile imports="github.com/Vilsol/lakta/pkg/config"
config.NewModule(
    config.WithConfigDirs(".", "./config"),
    config.WithStrict(),
)
```

```
config sections no module reads: modules.grpc.servre (this service reads: server)
```

The check covers the levels above each path something in the service reads. With a server at `modules.grpc.server.default` those are the other keys under `modules`, under `modules.grpc` and under `modules.grpc.server`. Top-level keys are never reported, so a block of your own next to `modules` is left alone.

## The native block

A module that wraps a library configured through a struct has one more block in its configuration, always named `native`. Its keys are the fields of the library's own config struct, so a library setting the module declares no key for can be set from a config file or an environment variable, without Go code:

```yaml
modules:
  http:
    fiber:
      default:
        port: 8080                  # the module's own keys
        read_timeout: 30s
        native:                     # fiber.Config
          stream_request_body: true
          case_sensitive: true
```

```
LAKTA_MODULES__HTTP__FIBER__DEFAULT__NATIVE__STREAM_REQUEST_BODY=true
```

### Keys

A key is the snake_case form of an exported Go field name of the library struct: `StreamRequestBody` is `stream_request_body`, and an acronym is one word, so `HTTP2` is `http2` and `SSLNegotiation` is `ssl_negotiation`. A nested struct is a nested block, as in `native.http2.max_concurrent_streams` on the Connect server. The fields of an embedded struct are keys of the struct that embeds it.

Only plain data is a key: booleans, numbers, strings and durations, lists and string-keyed maps of those, and nested structs made of them. Functions, interfaces and channels have no key and are still set in code, through the module's options.

The generated reference on each module page lists the keys of the block with the library's own field documentation.

### Checks

The block is loaded as strictly as the module's own keys. A key the library struct has no plain-data field for is an [unknown key](#unknown-keys):

```
unknown config key modules.http.fiber.default.native.stream_request_bdy (did you mean "stream_request_body"?)
```

A value is converted to the field's type the way any other key is (`30s`, or `"true"` and `"8080"` from an environment variable). One that cannot be converted is an error naming the full key:

```
key modules.http.fiber.default.native.concurrency must be of type int, got "many"
```

Every setting has one place. A library field the module has a key of its own for (fiber's `ReadTimeout`, set by `read_timeout`) is not a key of the block, and setting it there is an error that names the key to use:

```
key modules.http.fiber.default.native.read_timeout cannot be set in the native block: use modules.http.fiber.default.read_timeout
```

A field the module sets itself in code is rejected the same way:

```
key modules.http.management.default.native.tls_config cannot be set: the module sets that field itself
```

### Precedence and defaults

Within a module, lowest first:

```
the library's defaults and code escape hatches  <  the native block  <  the module's own keys
```

A code escape hatch is an option that hands the module a ready library struct, such as `fiberserver.WithDefaults`. A native key that is not set changes nothing: the field keeps what the escape hatch set, or the library's default.

Most native keys have no default of lakta's, because the library decides. The generated reference shows "default: the library's own" for those, and a value where the module does choose one (tint's `add_source`). [Describe mode](#describe-mode) lists only the native keys that are set.

Nothing under `native` is [reloadable](#reloadable-settings): a change takes effect after a restart.

### Modules with a native block

| Module | Block | Library struct |
|--------|-------|----------------|
| [Fiber HTTP](/lakta/modules/http/#native-settings) | `native` | `fiber.Config` |
| [Connect](/lakta/modules/connect/#native-settings) | `native` | `http.Server` |
| [Management server](/lakta/modules/management/#native-settings) | `native` | `http.Server` |
| [pgx](/lakta/modules/database/#native-settings) | `native` | `pgxpool.Config` |
| [Temporal](/lakta/modules/temporal/#native-settings) | `native.client`, `native.worker` | `client.Options`, `worker.Options` |
| [tint](/lakta/modules/logging/#native-settings) | `native` | `tint.Options` |

A module that builds several library structs names each part, as Temporal does.

The gRPC server, the gRPC client and OpenTelemetry have no `native` block. Their libraries are configured through functional options, which have no fields to name, so lakta declares their settings as keys of its own and the rest is passed in code (`grpcserver.WithServerOptions`, `grpcclient.WithDialOptions`). The scheduler has none for the same reason. The memory cache has none either: a cache is described by the module's own per-cache keys.

## Binding structs with config.Bind

`config.Bind[T]` is the high-level API for wiring config into typed structs with automatic hot-reload. Add it as a module in the runtime:

```go compile=stmt imports="github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/config"
type AppConfig struct {
    Workers int  `koanf:"workers"`
    Debug   bool `koanf:"debug"`
}

lakta.NewRuntime(
    config.NewModule(config.WithConfigDirs(".")),
    config.Bind[AppConfig]("app"),
)
```

Read the bound value anywhere you have a context:

```go compile=stmt imports="context,fmt,github.com/Vilsol/lakta/pkg/config"
type AppConfig struct{ Workers int }
cfg := config.Get[AppConfig](context.Background())
fmt.Println(cfg.Workers)
```

### Nested paths

```go compile=stmt imports="github.com/Vilsol/lakta/pkg/config"
type LimitsConfig struct {
    MaxItems int `koanf:"max_items"`
}
config.Bind[LimitsConfig]("app", "limits")
// reads from: app.limits
```

The struct must have a field for every key under the bound path, because [unknown keys](#unknown-keys) are rejected.

### Reacting to changes

```go compile=stmt imports="context,fmt,github.com/Vilsol/lakta/pkg/config"
type AppConfig struct{ Workers int }
binding := config.GetBinding[AppConfig](context.Background())
binding.OnChange(func(cfg *AppConfig) {
    // called after the new value is stored — config.Get returns new value here too
    fmt.Printf("workers updated: %d\n", cfg.Workers)
})
```

### Validation

If the struct implements `Validate() error`, it is called after every unmarshal. A failure at startup stops the service. On reload, the old value is preserved. The `required` and `enum` tags are enforced for a bound struct as they are for module config, and its `enum` values are matched in any case.

```go compile=decl imports="errors"
type AppConfig struct{ Workers int }

func (c *AppConfig) Validate() error {
    if c.Workers <= 0 {
        return errors.New("workers must be positive")
    }
    return nil
}
```

## Hot-reload

When config files change on disk, the module reloads them automatically (debounced, default 100ms). The reload sequence re-applies all sources in priority order, then notifies callbacks.

A reload is checked before it is committed. Every module that embeds `config.Base` validates its own section of the new configuration the same way it does at startup: unknown keys, `required` and `enum` tags, and `Validate()` methods. If any module's section fails, the whole reload is rejected, the error is logged, and the previous configuration stays live for every module.

Subscribe directly via `ReloadNotifier`. The config module registers it in DI, so a constructor can take it as a parameter:

```go compile=decl imports="github.com/knadh/koanf/v2,github.com/Vilsol/lakta/pkg/config"
type Watcher struct{}

func NewWatcher(notifier config.ReloadNotifier) *Watcher {
    notifier.OnReload(func(k *koanf.Koanf) {
        _ = k.Int("modules.grpc.server.default.port")
    })
    return &Watcher{}
}
```

> Callbacks run while the config module holds its write lock. Do not call back into the config module from inside a callback.

### Reloadable settings

A reload does not make every changed value take effect. A setting is *reloadable* when its config field, or a block the field sits in, is tagged `reload:"true"` and its module implements `lakta.HotReloadable`. A change to any other key is loaded but used only after a restart. On every reload the runtime compares the previous and the new configuration and logs, per module that embeds `config.Base`, what became of each changed key:

| Level | Message | Attributes |
|-------|---------|------------|
| info | `config reloaded` | `name`: the module; `applied`: the changed keys that were applied |
| warn | `config changed but takes effect only after a restart` | `name`: the module; `keys`: the changed keys that were not |

`applied` is derived from the tags, not from what the module did with the values. Configuration that fails validation never gets this far, because the reload is rejected before it is committed. A module can still refuse a committed reload for a reason validation cannot see (the auth verifier under a production profile, for example); it then logs its own error and keeps its previous settings, and its changed reloadable keys are still listed under `applied`.

The built-in modules apply these settings on reload:

| Module | Reloadable keys |
|--------|-----------------|
| [slog](/lakta/modules/logging/#slog-module) | `level`, `levels` |
| [Auth verifier](/lakta/modules/auth/#hot-reload) | `issuers`, `static_key`, `scope_claim`, `roles_claim` |
| [Memory cache](/lakta/modules/cache/#hot-reload) | `caches` |
| [Feature flags](/lakta/modules/feature-flags/#hot-reload) | `flags` |
| [Scheduler](/lakta/modules/workers/#hot-reload) | `jobs` |

The generated references mark reloadable keys: a `↻` badge on each module page, `reloadable: true` in `docs.yaml`, the sentence "Applied on config reload without a restart" at the end of the key's JSON Schema description, and `reloadable` in [describe mode](#describe-mode).

## Writing a Configurable module

Embed `config.Base[Config]` to have the runtime populate your config struct before `Init` runs. `config.NewBase(category, moduleType, name, &cfg)` binds the module to the path `modules.<category>.<moduleType>.<name>` and to the struct that path is loaded into:

```go compile=decl imports="context,github.com/Vilsol/lakta/pkg/config"
type Config struct {
    Workers int    `koanf:"workers"`
    Queue   string `koanf:"queue"`
}

type Module struct {
    config.Base[Config]

    config Config
}

func NewModule() *Module {
    m := &Module{config: Config{Workers: 4}}
    m.Base = config.NewBase(config.CategoryWorkflows, "processor", config.DefaultInstanceName, &m.config)

    return m
}

func (m *Module) Init(ctx context.Context) error {
    // m.config is fully populated here
    return nil
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

`Base` supplies nine methods:

| Method | Purpose |
|--------|---------|
| `Name()` | The instance name; an empty name becomes `default` |
| `ConfigPath()` | The koanf path of this instance's block |
| `LoadConfig(k)` | Unmarshals the block over the module's config and rejects unknown keys. The runtime calls it before `Init` when the path exists |
| `ValidateConfig()` | Checks the config against its `required`/`enum` tags and `Validate()` methods. The runtime calls it after `LoadConfig`, also when the path does not exist |
| `ValidateReload(k)` | Loads and validates this instance's block of a reloaded configuration on a copy; the config module rejects the whole reload when it fails |
| `DefaultConfig()` | A copy of the config as set in code (the defaults plus the options passed to `NewModule`), as it was when `NewBase` was called. Describe mode prints it as `default` |
| `CodeConfig()` | The same copy with its static type `Config`: what a module starts from when it rebuilds its config in `OnReload` |
| `DescribeConfig(k)` | Loads into a copy and returns it, for describe mode |
| `ConfigChanges(previous, current)` | Lists the keys of this instance's block that differ between two loads and whether each is tagged `reload:"true"`; the runtime uses it to [report a reload](#reloadable-settings) |

`ConfigPath` and `LoadConfig` are the `lakta.Configurable` interface, `ValidateConfig` is `lakta.ConfigValidator`, `ValidateReload` is `lakta.ValidatableModule`, `DescribeConfig` is `lakta.ConfigDescriber`, `DefaultConfig` is `lakta.ConfigDefaulter` and `ConfigChanges` is `lakta.ConfigChangeReporter`. A module can still implement them by hand with `config.UnmarshalKoanf(&cfg, k, path)` and `config.Validate(&cfg, path)`; `Base` exists so it does not have to. The full config.go pattern, with tags and a `Validate` method, is in [Writing a Custom Module](/lakta/guides/custom-module/).

## Describe mode

`LAKTA_DESCRIBE=config` makes `Run` print every module's configuration and return without initializing or starting anything. It reads only the base `lakta.*` files from the config directories (not `/etc/lakta`), plus `WithValues`; it ignores the profile overlay, environment variables and CLI flags, and skips validation, so a service whose required values exist only in a deployment can still be described. Set the renderer on the runtime:

```go compile=skip
lakta.NewRuntime(modules...).WithDescriber(reflectcfg.Describe).Run()
```

`reflectcfg.Describe` prints one YAML document with one entry per concrete key, in module and field order:

```yaml
entries:
  - key: modules.grpc.server.default.port
    type: uint16
    value: "9090"
    default: "50051"
    origin: file
    env: LAKTA_MODULES__GRPC__SERVER__DEFAULT__PORT
    reloadable: false
    secret: false
```

| Field | Meaning |
|-------|---------|
| `value` | The effective value: the code-level default overlaid by the config files and `WithValues` |
| `default` | The value set in code (the module's defaults plus the options passed to `NewModule`), before any configuration source. It comes from the module's `DefaultConfig() any`, which `config.Base` supplies. Omitted for a module without that method, and for a key that does not exist in code, such as an entry a config file adds to a map or list |
| `origin` | What set `value`: `file`, `override` (`WithValues`) or `default` (nothing did). A map of plain values whose entries come from both lists both, `file,override`. Omitted when the runtime has no config module |
| `env` | The environment variable that sets the key; empty for list items |
| `reloadable` | Whether the key is a [reloadable setting](#reloadable-settings) |
| `secret` | Fields tagged `secret:"true"` print `<redacted>` as `value` and `default` |

`reflectcfg.DescribeWith(docs)` adds a `description` to each entry; see [Generating Config Docs](/lakta/guides/config-docgen/#descriptions-in-describe-mode). Every module that implements `LoadConfig` also implements `DescribeConfig(k *koanf.Koanf) (any, error)`.

## Testing

A test that runs a runtime with the real config module should select the `test` profile (`config.WithProfile("test")` or `LAKTA_PROFILE=test`): without a profile the service counts as production and every shutdown waits out the 5-second [drain delay](#the-config-modules-own-section).

Use `testkit.NewHarness` to provide config without the file system:

```go compile=test imports="github.com/Vilsol/lakta/pkg/testkit"
h := testkit.NewHarness(t).WithData(map[string]any{
    "app": map[string]any{"workers": 8, "debug": true},
})
_ = h
```

Simulate hot-reload:

```go compile=test imports="github.com/knadh/koanf/v2,github.com/Vilsol/lakta/pkg/testkit"
h := testkit.NewHarness(t)
newK := koanf.New(".")
_ = newK.Load(testkit.MapProvider(map[string]any{"app": map[string]any{"workers": 16}}), nil)
h.Notifier().FireReload(newK)
```

## Quick reference

| Goal | How |
|------|-----|
| Load from files | `config.WithConfigDirs(...)`, `config.WithConfigName(...)` |
| Set a field in code | `NewModule(func(c *Config) { c.Field = v })`; configuration still overrides it |
| Override via env | `LAKTA_<KEY>` (`__` separates path segments) |
| Override via CLI | `config.WithArgs(os.Args[1:])`, then `--key=value` |
| Change env prefix | `config.WithEnvPrefix("MYAPP_")` |
| Bind to a struct | `config.Bind[T]("path")` as a module |
| Read bound value | `config.Get[T](ctx)` |
| React to reload | `config.GetBinding[T](ctx).OnChange(fn)` |
| Validate on load | `required` / `enum` tags, `Validate() error` on the struct |
| Set a library field the module has no key for | The module's [`native` block](#the-native-block) |
| Fail on sections nothing reads | `config.WithStrict()` |
| Change the shutdown drain delay | `modules.config.config.default.drain_delay`, or `config.WithDrainDelay(d)` |
| Generate module path | `config.ModulePath(category, type, instance)` |
| Raw koanf access | Take `*koanf.Koanf` as a constructor parameter, or `lakta.Invoke[*koanf.Koanf](ctx)` |
| Test without files | `testkit.NewHarness(t).WithData(map[string]any{...})` |
| Simulate reload in tests | `h.Notifier().FireReload(newKoanf)` |
