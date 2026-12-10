---
title: Migrating to v0.6
description: What to change in a service built on lakta v0.5.1 to run on v0.6.0, by where the change lands in your code.
---

v0.6.0 changes how a service is wired, how modules declare dependencies, how configuration is loaded and how servers, clients and background work run cross-cutting behaviour. This page lists what to change in a service that runs on v0.5.1. It is organised by what you have in your code, so skip the sections that do not apply.

Each entry says what changed, shows the v0.5.1 code and the v0.6 code, and notes behaviour that differs. Changes that compile and then act differently are collected again in [Compiles but behaves differently](#compiles-but-behaves-differently). Read that section even if the build is green.

## Upgrade order

1. **Bump every lakta module together.** They are released in lockstep and only tested together.

   ```bash
   go list -m all | awk '$1 ~ /^github.com\/Vilsol\/lakta/ {print $1 "@v0.6.0"}' | xargs go get
   go mod tidy
   ```

   A startup log line that begins `lakta modules are at different versions` names any module the bump missed.
2. **Fix `main.go`.** Replace the removed `WithXxx` setters ([Config in code](#config-in-code)) and the removed wiring calls ([main.go and wiring](#maingo-and-wiring)).
3. **Fix lookups.** Replace `lakta.GetInjector` and `do.Invoke` ([Handlers that looked up dependencies](#handlers-that-looked-up-dependencies)).
4. **Fix your own modules.** Start with `lakta.Provide(ctx, ...)`, which still compiles and fails at startup ([Your own modules](#your-own-modules)).
5. **Fix middleware, interceptors and clients.** Move auth, limits, error rendering and validation to slots ([Server middleware and interceptors](#server-middleware-and-interceptors), [Errors and validation wiring](#errors-and-validation-wiring), [Clients](#clients)).
6. **Fix the errors your handlers return** ([Errors your code returns](#errors-your-code-returns)). Most of this compiles unchanged and answers differently.
7. **Fix tests** ([Tests](#tests)).
8. **Run the service with its real configuration and read the startup error.** Configuration is now strict, and `Run` returns every config problem at once ([Config files](#config-files)).
9. **Read [Compiles but behaves differently](#compiles-but-behaves-differently)** before deploying.

`github.com/samber/do/v2` is no longer used by lakta. Once nothing in your code imports it, `go mod tidy` drops it.

## main.go and wiring

### A module that only registered application values

`lakta.Provide[T](ctx, provider)` is gone. `lakta.Provide(constructors...)` now returns a module that calls plain constructor functions at startup and registers what they return, so a module written only to register a value is no longer needed.

Before:

```go compile=skip
type MyModule struct{}

func (m *MyModule) Init(ctx context.Context) error {
    lakta.Provide(ctx, func(do.Injector) (*MyService, error) {
        return &MyService{}, nil
    })
    return nil
}

func (m *MyModule) Shutdown(ctx context.Context) error { return nil }

lakta.NewRuntime(
    config.NewModule(),
    NewMyModule(), // registers *MyService
    fiberserver.NewModule(fiberserver.WithRouter(registerRoutes)),
)
```

After:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/lakta,github.com/gofiber/fiber/v3"
type MyService struct{}

func NewMyService() *MyService { return &MyService{} }

func (s *MyService) Greet() string { return "hello" }

func registerRoutes(app *fiber.App, svc *MyService) {
    app.Get("/hello", func(c fiber.Ctx) error {
        return c.JSON(fiber.Map{"message": svc.Greet()})
    })
}

func newRuntime() *lakta.Runtime {
    return lakta.NewRuntime(
        config.NewModule(),
        lakta.Provide(NewMyService),
        fiberserver.NewModule(fiberserver.WithRouter(registerRoutes)),
    )
}
```

A constructor's parameters are resolved from DI and its results (minus a trailing `error`) are registered. See [Dependency Injection](/lakta/core-concepts/dependency-injection/).

### Routers that needed the context

`fiberserver.WithRouterCtx` and the `RouterCtx` type are removed. `WithRouter` accepts the same function, and also a function that takes its dependencies as parameters.

Before:

```go compile=skip
fiberserver.NewModule(
    fiberserver.WithRouterCtx(func(ctx context.Context, app *fiber.App) {
        reg, err := lakta.Invoke[*policy.Registry](ctx)
        if err != nil {
            panic(err)
        }
        registerRoutes(app, reg)
    }),
)
```

After:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/resilience/policy,github.com/gofiber/fiber/v3"
func registerRoutes(app *fiber.App, reg *policy.Registry) {
    // register routes that use reg
}

func newHTTPServer() *fiberserver.Module {
    return fiberserver.NewModule(fiberserver.WithRouter(registerRoutes))
}
```

In v0.5.1 every `WithRouter` router ran before every `WithRouterCtx` router. Routers now run in the order the options are written.

### Options that take your functions

These options now also accept a constructor whose parameters are resolved from DI. The v0.5.1 argument shapes are still accepted, so this is not required to compile:

| Option | v0.5.1 argument, still accepted | Also accepted in v0.6 |
|---|---|---|
| `grpcserver.WithService(desc, v)` | the implementation: `NewServer()` | a constructor: `NewServer` |
| `fiberserver.WithRouter(fn)` | `func(app *fiber.App)` | `func(app *fiber.App, deps...)`, optionally with a `context.Context` and an `error` result |
| `connect.WithService(v)` | a `connect.ServiceRegistrar` | `func(deps...) connect.ServiceRegistrar` |
| `connect.WithHandler(path, v)` | an `http.Handler` | `func(deps...) http.Handler` |
| `temporal.WithRegistrar(fn)` | `func(ctx context.Context, w worker.Worker) error` | `func(w worker.Worker, deps...)` |
| `scheduler.WithJob(name, schedule, fn)` | `func(ctx context.Context) error` | `func(ctx context.Context, deps...) error` |

These parameters are now typed `any`. A function of the wrong shape used to be a compile error and is now a panic at the call site, when `main` builds the module list.

### One-off commands

A command that initialised modules by hand (a migration entrypoint, for example) used the injector directly. `lakta.WithInjector` is removed, the `Init` of a built-in module now has parameters and results of its own, and the per-module `Config.LoadFromKoanf` methods are removed.

Before:

```go compile=skip
ctx := lakta.WithInjector(context.Background(), do.New())

cfgModule := config.NewModule(config.WithConfigDirs(".", "./config"))
if err := cfgModule.Init(ctx); err != nil {
    return err
}

cfg := pgx.NewConfig()
if err := cfg.LoadFromKoanf(cfgModule.Koanf(), config.ModulePath(config.CategoryDB, "pgx", "default")); err != nil {
    return err
}
```

After:

```go compile imports="context,github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/db/drivers/pgx,github.com/Vilsol/lakta/pkg/lakta"
ctx := lakta.NewContext(context.Background())

cfgModule := config.NewModule(config.WithConfigDirs(".", "./config"))
if err := lakta.InitModule(ctx, cfgModule); err != nil {
    panic(err)
}

cfg := pgx.NewConfig()
if err := config.UnmarshalKoanf(&cfg, cfgModule.Koanf(), config.ModulePath(config.CategoryDB, "pgx", "default")); err != nil {
    panic(err)
}
```

`config.UnmarshalKoanf` existed in v0.5.1 but is now strict: a key under the path that the struct has no field for is an error.

### The SQL builder

`sql.Module.GetInstance(injector)` is removed. Take `*squirrel.StatementBuilderType` as a constructor parameter, or look it up with `lakta.Invoke[*squirrel.StatementBuilderType](ctx)`.

## Config in code

### Setting a config field

The 72 `WithXxx` options that only assigned one config field are removed. Every module's `Option` is a `func(*Config)`, so set the field in a function literal. The complete list, with the field each one set, is under [Removed setters](#removed-setters).

Before:

```go compile=skip
grpcserver.NewModule(
    grpcserver.WithName("internal"),
    grpcserver.WithPort(9000),
    grpcserver.WithHealthCheck(true),
)

pgx.NewModule(
    pgx.WithMaxOpenConns(20),
    pgx.WithStatementTimeout(5*time.Second),
)

otel.NewModule(otel.WithServiceName("orders"), otel.WithSampleRate(0.1))
```

After:

```go compile imports="time,github.com/Vilsol/lakta/pkg/db/drivers/pgx,github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/otel"
grpcserver.NewModule(
    grpcserver.WithName("internal"),
    func(c *grpcserver.Config) {
        c.Port = 9000
        c.HealthCheck = true
    },
)

pgx.NewModule(func(c *pgx.Config) {
    c.MaxOpenConns = 20
    c.StatementTimeout = 5 * time.Second
})

otel.NewModule(func(c *otel.Config) {
    c.ServiceName = "orders"
    c.SampleRate = 0.1
})
```

Named options remain for what a config file cannot hold: `WithName`, routers, services, interceptors, credentials, TLS providers. As in v0.5.1, a value set in code is a default that configuration overrides.

Values set in code are now validated like values from a file. `pgx.NewModule(func(c *pgx.Config) { c.MaxOpenConns = 0 })` fails startup.

### fiber settings

`fiberserver.WithDefaults(fiber.Config{...})` still exists. Two things changed:

- An `ErrorHandler` or `StructValidator` set inside the `fiber.Config` passed to `WithDefaults` is ignored, because the pipeline's built-in error handler and validator take precedence. Pass them with `fiberserver.WithErrorHandler(h)` and `fiberserver.WithStructValidator(v)`, which replace the built-ins.
- Timeouts, body limit, buffer sizes and proxy settings are now fields of `fiberserver.Config`. A value for one of them in `WithDefaults` becomes that field's code default, so setting the field directly is equivalent and shorter:

```go compile imports="time,github.com/Vilsol/lakta/pkg/http/fiber"
fiberserver.NewModule(func(c *fiberserver.Config) {
    c.ReadTimeout = 30 * time.Second
    c.WriteTimeout = 30 * time.Second
})
```

### Changed signatures

| Symbol | v0.5.1 | v0.6 |
|---|---|---|
| `(*slog.Config).ParseLevel`, `ParseLevels` (lakta's `pkg/logging/slog`) | no result | return `error` |
| `(*pgx.Config).ParseLogLevel` | returns `tracelog.LogLevel` | returns `(tracelog.LogLevel, error)` |
| `verifier.Config.StaticKey` | `*StaticKey`, nil when unused | `StaticKey`, active only while `Secret` is set |
| `slog.Config.GlobalDefault` | `bool`, never read | renamed `Global`, and it now decides whether the module calls `slog.SetDefault` |
| `reflectcfg.Reflect` | `Reflect(entries, modVersions)` | `Reflect(entries)` |
| `authconnect.New` | returns `func(ctx context.Context) (connect.Interceptor, error)` | returns `any`, a constructor for `connect.WithSlot` |

## Config files

### Unknown keys stop the service

Loading is strict. A key in a module's block that the module's config struct has no field for used to be ignored and is now a startup error with a hint. The same applies to environment variables, CLI flags and structs bound with `config.Bind`.

Before, accepted (tint has no `level` key, so the line did nothing):

```yaml
modules:
  logging:
    tint:
      default:
        level: "debug"
        time_format: "2006-01-02T15:04:05.000Z07:00"
```

After:

```yaml
modules:
  logging:
    slog:
      default:
        level: "debug"
    tint:
      default:
        time_format: "2006-01-02T15:04:05.000Z07:00"
```

The error names the key and the closest valid one:

```
unknown config key modules.grpc.server.default.prot (did you mean "port"?)
```

A struct bound with `config.Bind` needs a field for every key under its path. A leftover `LAKTA_MODULES__...` environment variable for a key that no longer exists stops the service too. See [Unknown keys](/lakta/core-concepts/configuration/#unknown-keys).

### fiber keys that are not lakta's own

In v0.5.1 any `fiber.Config` field could be written directly in the fiber block (the `Raw` passthrough). Now eleven of them are keys of the module and stay where they were, and every other one moves under `native`, with the same name.

| Stays in the module's block | Moves under `native` |
|---|---|
| `app_name`, `body_limit`, `read_timeout`, `write_timeout`, `idle_timeout`, `read_buffer_size`, `write_buffer_size`, `proxy_header`, `trust_proxy`, `trust_proxy_config`, `enable_ip_validation` | everything else: `server_header`, `strict_routing`, `case_sensitive`, `concurrency`, `disable_keepalive`, ... |

Before:

```yaml
modules:
  http:
    fiber:
      default:
        port: 8080
        read_timeout: 30s
        case_sensitive: true
        server_header: "orders"
```

After:

```yaml
modules:
  http:
    fiber:
      default:
        port: 8080
        read_timeout: 30s
        native:
          case_sensitive: true
          server_header: "orders"
```

A key under `native` is the snake_case name of the Go field and is checked as strictly as any other. Three fiber fields had no snake_case key in v0.5.1 and were matched by their Go name; they are now `native.stream_request_body`, `native.disable_pre_parse_multipart_form` and `native.request_methods`. Connect, the management server, pgx, Temporal and tint gained a `native` block as well. See [The native block](/lakta/core-concepts/configuration/#the-native-block).

In v0.5.1 a `read_timeout`, `write_timeout` or `idle_timeout` of `0` was replaced by the default. `0` is now passed to fiber as written: no read or write limit, and an idle timeout equal to the read timeout.

### Renamed key

| Module | v0.5.1 | v0.6 |
|---|---|---|
| `logging.slog` | `global_default` | `global` |

`global_default` was never read. `global: false` now does what the name says: the instance does not call `slog.SetDefault`.

### Values that are now rejected

`required` and `enum` tags are enforced, enum values are matched in any case and stored in the listed spelling, and config structs have validation rules. A zero that a library used to replace with its own default is rejected instead. Everything below fails before any module initialises. Where v0.5.1 accepted the value and did something else with it, that is given in parentheses.

| Module | Rejected |
|---|---|
| `logging.slog` | a `level` or `levels` entry outside `debug`, `info`, `warn`, `warning`, `error` (was: treated as `debug`); `format` outside `json`, `text` |
| `db.pgx` | `log_level` empty or outside `trace`, `debug`, `info`, `warn`, `warning`, `error`, `none` (was: treated as `info`); `max_open_conns` below 1; an empty `migrations.lock` |
| `otel.otel` | `protocol` empty or outside `grpc`, `http/protobuf`, `http/json`; an unknown entry in `signals`; an unknown key or value in `exporters`, also while `enabled` is false; `sample_rate` outside 0 to 1; `metric_interval` or `runtime_interval` not positive |
| `http.fiber` | `body_limit`, `read_buffer_size` or `write_buffer_size` not positive (was: fiber's default); a `trust_proxy_config.proxies` entry that is not an IP or CIDR (was: a warning from fiber) |
| `http.connect` | `max_header_bytes` not positive (was: `0` meant net/http's 1 MiB, which is now the explicit default) |
| `http.connect_client` | `token_url` without `client_id` or `client_secret_file` |
| `grpc.server`, `grpc.client` | in the new `keepalive` block: a `time` below 1s (server) or 10s (client), a `timeout` or `min_time` that is not positive |
| `auth.verifier` | an issuer `clock_skew` below 0 or above `5m` (was: clamped); `static_key.algorithm` other than `HS256` |
| `debug.actuator` | `show_values` empty (was: `never`) or outside `never`, `always`, `when_authorized` |
| `events.bus` | `buffer_size` below 1 |
| `workers.scheduler` | an invalid `timezone`; a negative job `jitter`; a job `overlap` outside `skip`, `queue`, `allow`; a job that has no handler registered with `WithJob` (was: skipped) |
| `cache.memory` | a negative `max_size`, `ttl` or `ttl_access` |
| `resilience.policy` | a policy without any primitive, and the rules listed under [Resilience](/lakta/modules/resilience/) |
| any `tls` block | `cert_file` without `key_file` or the reverse; `client_ca_file` or a `client_auth` other than `none` without a certificate; `client_auth` outside `none`, `request`, `require`, `verify`, `require_and_verify` |

`Run` returns one error that lists every problem with its full key. See [Checks at startup](/lakta/core-concepts/configuration/#checks-at-startup).

### Sections no module reads

A block next to a module's block that no module in the service reads (`modules.grpc.servre`) is logged at startup as `config sections no module in this service reads`. It is a warning because services may share a config file. `config.WithStrict()` turns it into a startup error.

## Handlers that looked up dependencies

### `lakta.GetInjector` and `do.Invoke`

`lakta.GetInjector` is removed along with samber/do. Use `lakta.Invoke`, which existed in v0.5.1 and still works with any context derived from the runtime's: a handler's, a job's, an activity's.

Before:

```go compile=skip
pool, err := do.Invoke[*pgxpool.Pool](lakta.GetInjector(ctx))
if err != nil {
    return err
}
```

After:

```go compile imports="context,github.com/Vilsol/lakta/pkg/lakta,github.com/jackc/pgx/v5/pgxpool"
var ctx context.Context // the handler's context

pool, err := lakta.Invoke[*pgxpool.Pool](ctx)
if err != nil {
    panic(err)
}
_ = pool
```

`lakta.MustInvoke[T](ctx)` panics instead of returning an error.

### `lakta.Invoke` on every request

This still compiles and works. Moving the dependency to a constructor parameter is optional, but a missing provider then fails at startup instead of on the first request.

Before:

```go compile=skip
func registerRoutes(app *fiber.App) {
    app.Get("/restaurants/:id", getRestaurant)
}

func getRestaurant(c fiber.Ctx) error {
    client, err := lakta.Invoke[v1.DataServiceClient](c.Context())
    if err != nil {
        return err
    }

    resp, err := client.GetRestaurant(c.Context(), &v1.GetRestaurantRequest{Id: c.Params("id")})
    // ...
}

fiberserver.NewModule(fiberserver.WithRouter(registerRoutes))
```

After:

```go compile=skip
type handlers struct {
    data v1.DataServiceClient
}

func newHandlers(data v1.DataServiceClient) *handlers {
    return &handlers{data: data}
}

func registerRoutes(app *fiber.App, h *handlers) {
    app.Get("/restaurants/:id", h.getRestaurant)
}

func (h *handlers) getRestaurant(c fiber.Ctx) error {
    resp, err := h.data.GetRestaurant(c.Context(), &v1.GetRestaurantRequest{Id: c.Params("id")})
    // ...
}

lakta.NewRuntime(
    // ...
    lakta.Provide(newHandlers),
    fiberserver.NewModule(fiberserver.WithRouter(registerRoutes)),
)
```

The same applies to gRPC services (`grpcserver.WithService(desc, NewServer)` with `func NewServer(db *squirrel.StatementBuilderType) *Server`) and to Temporal activities (a struct of activities built by a constructor and registered in `WithRegistrar`). The [microservices example](/lakta/guides/microservices-example/) was migrated this way.

### The request ID

`connect.RequestID(ctx)` is replaced by `lakta.RequestID(ctx)`, which works on fiber, gRPC and Connect.

## Your own modules

### What keeps working

A v0.5.1 module still compiles and runs when it has `Init(ctx context.Context) error`, hand-written `ConfigPath()` and `LoadConfig()`, `Provides()` and `Dependencies()`, embeds `lakta.NamedBase` and registers values with `lakta.ProvideValue(ctx, v)`. `lakta.Module` now requires only `Shutdown`; the runtime finds `Init` by name.

What does not:

| In your module | Change |
|---|---|
| `lakta.Provide(ctx, func(do.Injector) (T, error) {...})` | return the value from `Init`, or call `lakta.ProvideValue(ctx, v)`. See the warning below |
| `do.Invoke[T](lakta.GetInjector(ctx))` | `lakta.Invoke[T](ctx)`, or an `Init` parameter |
| a value declared in `Provides()` but registered in `Start` or `StartAsync` | register it during `Init` |
| `config.Passthrough[T]` | `config.Native[T]`, or `map[string]any` to keep the old behaviour |
| calling another module's `Init(ctx)` | `lakta.InitModule(ctx, m)` |
| calling `Init` through a `lakta.Module` value | not possible; use `lakta.InitModule(ctx, m)` |

**`lakta.Provide(ctx, provider)` still compiles.** The new `lakta.Provide` takes `...any`, so an old call type-checks as long as your module still imports samber/do. It then fails at startup:

```
failed initializing module *mymodule.Module: panic: lakta: constructor must be a function, got *context.valueCtx
```

Search for `lakta.Provide(ctx` before the first run.

### Declaring through the Init signature

`Init` parameters are now the module's dependencies and its results are what it provides. `config.Base[Config]` supplies `Name`, `ConfigPath`, `LoadConfig` and `DescribeConfig`. Rewriting a module this way is optional and removes most of its boilerplate.

Before:

```go compile=skip
type Module struct {
    lakta.NamedBase

    config Config
}

func NewModule(options ...Option) *Module {
    cfg := NewConfig(options...)
    return &Module{NamedBase: lakta.NewNamedBase(cfg.Name), config: cfg}
}

func (m *Module) ConfigPath() string {
    return config.ModulePath("app", "search", m.config.Name)
}

func (m *Module) LoadConfig(k *koanf.Koanf) error {
    return config.UnmarshalKoanf(&m.config, k, m.ConfigPath())
}

func (m *Module) Init(ctx context.Context) error {
    client := &Client{address: m.config.Address()}

    if h, err := lakta.Invoke[*health.Health](ctx); err == nil {
        if err := h.Register(health.Config{Name: "search", Check: client.Ready}); err != nil {
            return err
        }
    }

    lakta.ProvideValue(ctx, client)
    return nil
}

func (m *Module) Provides() []reflect.Type {
    return []reflect.Type{reflect.TypeFor[*Client]()}
}

func (m *Module) Dependencies() ([]reflect.Type, []reflect.Type) {
    return nil, []reflect.Type{reflect.TypeFor[*koanf.Koanf](), reflect.TypeFor[*health.Health]()}
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

After:

```go compile=decl imports="context,fmt,github.com/Vilsol/lakta/pkg/config,github.com/Vilsol/lakta/pkg/lakta,github.com/hellofresh/health-go/v5"
type Config struct {
    Name string `koanf:"-"`
    Host string `koanf:"host" required:"true"`
    Port uint16 `koanf:"port" required:"true"`
}

func NewDefaultConfig() Config {
    return Config{Name: config.DefaultInstanceName, Host: "localhost", Port: 9200}
}

func (c *Config) Address() string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

type Option func(*Config)

type Client struct{ address string }

func (c *Client) Ready(context.Context) error { return nil }

type Module struct {
    config.Base[Config]

    config Config
}

func NewModule(options ...Option) *Module {
    m := &Module{config: config.Apply(NewDefaultConfig(), options...)}
    m.Base = config.NewBase("app", "search", m.config.Name, &m.config)

    return m
}

func (m *Module) Init(_ context.Context, h lakta.Optional[*health.Health]) (*Client, error) {
    client := &Client{address: m.config.Address()}

    if registry, ok := h.Get(); ok {
        if err := registry.Register(health.Config{Name: "search-" + m.Name(), Check: client.Ready}); err != nil {
            return nil, err
        }
    }

    return client, nil
}

func (m *Module) Shutdown(context.Context) error { return nil }
```

A plain parameter is a required dependency, `lakta.Optional[T]` one the module can run without, and a nil result is not registered. The full pattern, including validation, hot reload and options that accept constructors, is in [Writing a Custom Module](/lakta/guides/custom-module/).

### Register during Init

The runtime now checks, just before each module's `Init`, that every type it requires was registered. A module that lists a type in `Provides()` and registers it later, as v0.5.1's pgx module did in `StartAsync`, breaks its dependents:

```
module *orders.Module requires *search.Client: *search.Module declares it but did not provide it during Init: unmet module dependency
```

Build the value in `Init` and return it. If it needs I/O to become usable, return a handle that connects lazily and do the I/O in `Start` or `StartAsync`.

### Strict config in your module

A module that loads its block with `config.UnmarshalKoanf`, or embeds `config.Base`, now rejects keys its struct has no field for. A module that unmarshals with koanf directly is unaffected.

`config.Passthrough[T]` is removed. It was a `map[string]any` with a type parameter for the doc generator.

Before:

```go compile=skip
type Config struct {
    Host string                          `koanf:"host"`
    Raw  config.Passthrough[fiber.Config] `koanf:",remain"`
}
```

After, with the library's fields under a typed and checked `native` key:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/config,github.com/gofiber/fiber/v3"
type Config struct {
    Host   string                      `koanf:"host"`
    Native config.Native[fiber.Config] `koanf:"native"`
}

func (c *Config) ToFiberConfig() fiber.Config {
    cfg := fiber.Config{}
    c.Native.Apply(&cfg)

    return cfg
}
```

This moves the keys in your users' config files under `native`. To keep them where they are, declare `Raw map[string]any` with `koanf:",remain"` and decode it yourself as before; a `remain` field still collects the keys strict loading would reject. See [Exposing a library's config struct](/lakta/guides/custom-module/#exposing-a-librarys-config-struct).

### A module that configuration switches off

A module that returns early from `Init` when disabled registers nothing, and a module that requires its type now fails startup with `declares it but did not provide it during Init`. Implement `Enabled() bool` instead: the runtime skips a disabled module entirely and says so in the error its dependents get. See [Letting configuration switch the module off](/lakta/guides/custom-module/#letting-configuration-switch-the-module-off).

## Server middleware and interceptors

fiber, gRPC and Connect now run cross-cutting behaviour in the same named slots, in a fixed order: telemetry, request ID, access log, error boundary, recovery, limits, deadline, auth, authz, validate, user. Each server module has `WithSlot`, `ReplaceSlot` and `WithRequiredSlots`. See [Request Pipeline](/lakta/core-concepts/pipeline/).

### Authentication on fiber

`authfiber.New(reg, name)` returned a `fiber.Handler` for a route or group. `authfiber.New(opts...)` now returns a constructor for the auth slot, which covers every route. It takes the `*verifier.Registry` from DI. `authfiber.Optional` is replaced by the `WithOptional` option.

Before:

```go compile=skip
import authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"

func registerRoutes(ctx context.Context, app *fiber.App) {
    reg, err := lakta.Invoke[*verifier.Registry](ctx)
    if err != nil {
        panic(err)
    }
    authn, err := authfiber.New(reg, config.DefaultInstanceName)
    if err != nil {
        panic(err)
    }

    app.Get("/status", status)

    items := app.Group("/items", authn)
    items.Get("/", listItems)
    items.Post("/", authfiber.RequireScope("items:write"), createItem)
}

fiberserver.NewModule(fiberserver.WithRouterCtx(registerRoutes))
```

After:

```go compile=decl
import (
    "strings"

    "github.com/gofiber/fiber/v3"

    authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
    fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
)

func registerRoutes(app *fiber.App) {
    app.Get("/status", status)

    items := app.Group("/items")
    items.Get("/", listItems)
    items.Post("/", authfiber.RequireScope("items:write"), createItem)
}

// procedure is the method and the route pattern, for example "GET /items/:id".
func isPublic(procedure string) bool {
    _, path, _ := strings.Cut(procedure, " ")
    return !strings.HasPrefix(path, "/items")
}

func newHTTPServer() *fiberserver.Module {
    return fiberserver.NewModule(
        fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New(authfiber.WithPublic(isPublic))),
        fiberserver.WithRouter(registerRoutes),
    )
}

func status(c fiber.Ctx) error     { return c.SendStatus(fiber.StatusOK) }
func listItems(c fiber.Ctx) error  { return c.SendStatus(fiber.StatusOK) }
func createItem(c fiber.Ctx) error { return c.SendStatus(fiber.StatusCreated) }
```

- Every route requires a token unless `WithPublic` accepts it. A request that matches no route answers 401 without one.
- An invalid token is rejected on public routes too.
- `authfiber.New(authfiber.WithOptional())` lets every request through and leaves authorisation to `RequireScope` and its siblings, which are unchanged.

See [Authentication](/lakta/modules/auth/).

### Authentication on gRPC

`authgrpc.NewUnaryServerInterceptor` and `NewStreamServerInterceptor` are replaced by `authgrpc.New(opts...)`, one slot entry that covers unary and streaming RPCs.

Before:

```go compile=skip
import authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"

// reg is the *verifier.Registry.
interceptor, err := authgrpc.NewUnaryServerInterceptor(reg, config.DefaultInstanceName)
if err != nil {
    return err
}

grpcserver.NewModule(
    grpcserver.WithService(&v1.MyService_ServiceDesc, NewServer()),
    grpcserver.WithUnaryInterceptor(interceptor),
)
```

After:

```go compile imports="github.com/Vilsol/lakta/pkg/auth/grpc,github.com/Vilsol/lakta/pkg/grpc/server"
grpcserver.NewModule(
    grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New(
        authgrpc.WithPublic(func(procedure string) bool {
            return procedure == "/example.v1.CatalogService/ListItems"
        }),
    )),
    grpcserver.WithRequiredSlots(grpcserver.SlotAuth),
)
```

`WithPublic` replaces wrapping the interceptor in a `selector`. The module's own health service (`health_check`) bypasses the auth slot.

### Authentication on Connect

Before:

```go compile=skip
connect.WithSlot(connect.SlotAuth, authconnect.New(
    authconnect.WithPublicProcedures(func(procedure string) bool { return procedure == "/pkg.Svc/Public" }),
))
```

After:

```go compile imports="github.com/Vilsol/lakta/pkg/auth/connect,github.com/Vilsol/lakta/pkg/http/connect"
connect.NewModule(
    connect.WithSlot(connect.SlotAuth, authconnect.New(
        authconnect.WithPublic(func(procedure string) bool { return procedure == "/pkg.Svc/Public" }),
    )),
)
```

### Authorizers on Connect

`authconnect.Authorizer` is gone. An authorizer is now an `authz.Authorizer` from the new module `pkg/auth/authz`, the same interface on fiber, gRPC and Connect. It answers for one call instead of supplying an interceptor and a mounted-service hook.

Before:

```go compile=skip
type Authorizer interface {
    Slot() func(ctx context.Context) (connectrpc.Interceptor, error)
    Mounted(ctx context.Context, services []connect.MountedService) error
}

// scopes maps a procedure to the scope its caller needs; "" is public.
type authorizer struct{ scopes map[string]string }

func (a *authorizer) Slot() func(ctx context.Context) (connectrpc.Interceptor, error) {
    return func(context.Context) (connectrpc.Interceptor, error) { return &scopeInterceptor{scopes: a.scopes}, nil }
}

func (a *authorizer) Mounted(_ context.Context, services []connect.MountedService) error {
    // fail for an RPC of a mounted service that has no entry in a.scopes
}

func (a *authorizer) IsPublic(procedure string) bool { return a.scopes[procedure] == "" }

connect.NewModule(authconnect.WithAuthorizer(&authorizer{scopes: scopes}))
```

After, when the authorizer was a table of scopes or roles, the built-in `authz.Rules` replaces it together with its interceptor and its coverage check:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/auth/authz,github.com/Vilsol/lakta/pkg/auth/connect,github.com/Vilsol/lakta/pkg/http/connect"
func newServer() *connect.Module {
    return connect.NewModule(
        authconnect.WithAuthorizer(authz.Rules{
            "/notes.v1.NoteService/Get":    authz.AnyScope("notes:read"),
            "/notes.v1.NoteService/Delete": authz.Role("admin"),
            "/notes.v1.NoteService/Ping":   authz.Public(),
        }),
        connect.WithRequiredSlots(connect.SlotAuth, connect.SlotAuthz),
    )
}
```

An authorizer that decides some other way keeps its own type and changes its methods:

| v0.5.1 | v0.6 |
|---|---|
| `Slot()` returning an interceptor factory | `Authorize(ctx, procedure) error`: nil allows the call, an `AppError` refuses it. The add-on supplies the interceptor, for unary and streaming RPCs |
| `Mounted(ctx, services)` | optional `Covers(ctx, procedures []string) error` (`authz.Coverage`), called once at `Init` with the full name of every RPC that passes through the slots; an error fails startup |
| `IsPublic(procedure) bool` | unchanged; the interface is now named `authz.PublicProcedures` |
| `authconnect.WithAuthorizer(a, opts...)` taking an `Authorizer` | takes an `authz.Authorizer`, or a constructor returning one whose parameters come from DI |

`Covers` receives procedure names, not descriptors, and leaves out services mounted with `WithHandler` or `WithUnprotectedHandler`, which the slots never see. See [Authorization](/lakta/modules/auth/#authorization).

In releases after v0.6.0 an authorizer that kept its own interceptor for more than a yes or no can drop it for optional interfaces; see [Handing on the caller and checking the request](/lakta/modules/auth/#handing-on-the-caller-and-checking-the-request):

| The interceptor did | Implement instead |
|---|---|
| put a resolved principal into the handler's context | `authz.ContextAuthorizer`: `AuthorizeContext(ctx, procedure) (context.Context, error)`, called once `Authorize` has allowed the call |
| check a field of the request message, unary or streamed | `authz.MessageAuthorizer`: `AuthorizeMessage(ctx, procedure, msg any) error` |
| read the descriptors from `Mounted`, for example to take its rules from method options | `authconnect.MountedAuthorizer`: `MountedConnect(ctx, services)`, the old `Mounted` under a new name, called by `WithAuthorizer` with the services the slots guard |

In v0.6.0 itself, which has none of these, such an authorizer adds its own `connect.WithMountedHook` next to `WithAuthorizer`, or keeps its own interceptor in `SlotAuthz`.

### Limits

The resilience add-ons take the policy name first and the registry from DI, and go in the limits slot.

Before:

```go compile=skip
import (
    resfiber "github.com/Vilsol/lakta/pkg/resilience/fiber"
    resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
)

fiberserver.NewModule(
    fiberserver.WithRouterCtx(func(ctx context.Context, app *fiber.App) {
        reg, _ := lakta.Invoke[*policy.Registry](ctx)
        mw, _ := resfiber.New(reg, "api")
        app.Use(mw)
    }),
)

serverInterceptor, err := resgrpc.NewUnaryServerInterceptor(reg, "api")
```

After:

```go compile imports="github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/resilience/fiber,github.com/Vilsol/lakta/pkg/resilience/grpc"
fiberserver.NewModule(
    fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api")),
)

grpcserver.NewModule(
    grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New("api")),
)
```

- `resfiber.Middleware(reg, "api")` has the signature the old `resfiber.New` had, for a middleware on one route or group.
- `resgrpc.New` covers streaming RPCs as well; the old interceptor was unary only.
- `resgrpc.NewServerInHandle("api")` goes to `grpcserver.WithTapHandle`.

See [Resilience](/lakta/modules/resilience/).

### Your own gRPC interceptors

`grpcserver.WithUnaryInterceptor` and `WithStreamInterceptor` still take an interceptor and still run it innermost, now in `SlotUser`. The `Config.UnaryInterceptors` and `Config.StreamInterceptors` fields are removed. An interceptor that authenticates, limits or sets a deadline belongs in that slot instead:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/grpc/server,google.golang.org/grpc"
func newServer(unary grpc.UnaryServerInterceptor, stream grpc.StreamServerInterceptor) *grpcserver.Module {
    return grpcserver.NewModule(
        grpcserver.WithSlot(grpcserver.SlotAuthz, grpcserver.Interceptors{Unary: unary, Stream: stream}),
    )
}
```

An entry in `SlotAuth` or `SlotAuthz` that covers only unary or only streaming RPCs fails `Init`. See [gRPC server](/lakta/modules/grpc-server/#interceptor-pipeline).

### Your own fiber middleware

Middleware a router adds with `app.Use` still works and runs inside the whole pipeline. Middleware that should run at a fixed position on every route goes in a slot: `fiberserver.WithSlot(fiberserver.SlotUser, mw)`.

### Connect slots

`connect.WithSlot` used to replace what a slot held, the built-in included. It now appends after the built-in, and `connect.ReplaceSlot` replaces. `connect.SlotOtel` is renamed `connect.SlotTelemetry`.

Before:

```go compile=skip
connect.NewModule(
    connect.WithSlot(connect.SlotOtel, myTelemetry), // replaced the built-in
)
```

After:

```go compile=decl imports="github.com/Vilsol/lakta/pkg/http/connect"
func newServer(myTelemetry connect.InterceptorFactory) *connect.Module {
    return connect.NewModule(
        connect.ReplaceSlot(connect.SlotTelemetry, myTelemetry),
    )
}
```

A `connect.WithSlot` left unchanged on a slot with a built-in (telemetry, request ID, access log, error boundary, recovery, deadline, validate) now runs both. Slots without a built-in (auth, authz, user) behave as before, except that a second `WithSlot` adds a second entry instead of overwriting the first.

`connect.Slot` is now `lakta.Slot`, with `SlotLimits` added between recovery and deadline.

## Errors and validation wiring

Error rendering and request validation are built into every server module. Remove the wiring.

Before:

```go compile=skip
import (
    errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
    errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
    valfiber "github.com/Vilsol/lakta/pkg/validation/fiber"
    valgrpc "github.com/Vilsol/lakta/pkg/validation/grpc"
)

fiberserver.NewModule(
    fiberserver.WithErrorHandler(errfiber.ErrorHandler()),
    fiberserver.WithStructValidator(valfiber.New()),
)

v, err := valgrpc.NewValidator()
if err != nil {
    return err
}

grpcserver.NewModule(
    grpcserver.WithUnaryInterceptor(errgrpc.UnaryServerInterceptor()),
    grpcserver.WithStreamInterceptor(errgrpc.StreamServerInterceptor()),
    grpcserver.WithUnaryInterceptor(valgrpc.UnaryServerInterceptor(v)),
    grpcserver.WithStreamInterceptor(valgrpc.StreamServerInterceptor(v)),
)
```

After:

```go compile imports="github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/http/fiber"
fiberserver.NewModule()

grpcserver.NewModule()
```

Leaving the old gRPC wiring in place compiles: the four interceptors land in `SlotUser`, so every request is validated twice and every failure is rendered and logged twice. On fiber the old options replace the built-in handler and validator with the same ones.

To change the built-ins, replace the slot (`fiberserver.WithErrorHandler(h)`, `fiberserver.WithStructValidator(v)`, `grpcserver.ReplaceSlot(grpcserver.SlotErrorBoundary, ...)`). To map a driver's or library's error to a status once for all transports, provide an `*apperrors.Mappers`. See [Error Handling](/lakta/modules/errors/) and [Validation](/lakta/modules/validation/).

If a service did **not** wire these in v0.5.1, it gets them now. That changes its responses; see [Error responses](#error-responses) and [New defaults](#new-defaults).

## Errors your code returns

v0.6 has one way to say what a caller should see: an `*apperrors.AppError`. Any other error a handler returns is an internal failure, answered with `INTERNAL` and written to the log. The rule and the reasons are on the [Error Handling](/lakta/modules/errors/) page; this section lists what v0.5.1 code has to change. The snippets import `github.com/Vilsol/lakta/pkg/errors` as `apperrors`.

### oops errors with a `Class*` tag

The `apperrors.Class*` tags are removed, and an oops error is no longer classified by its tags or its code: it is always `INTERNAL`. Build the outcome as an `AppError`. oops stays the tool for wrapping failures.

Before:

```go compile=skip
func (s *Server) GetNote(ctx context.Context, id string) (*Note, error) {
    note, err := s.repo.Find(ctx, id)
    if errors.Is(err, sql.ErrNoRows) {
        return nil, oops.In("notes").Code("NOTE_NOT_FOUND").Tags(apperrors.ClassNotFound).Public("note not found").Wrap(err)
    }
    // ...
}
```

After:

```go compile=decl
import (
    "context"
    "database/sql"
    "errors"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
    "github.com/samber/oops"
)

type Note struct{ ID string }

type Repo interface {
    Find(ctx context.Context, id string) (*Note, error)
}

type Server struct{ repo Repo }

func (s *Server) GetNote(ctx context.Context, id string) (*Note, error) {
    note, err := s.repo.Find(ctx, id)
    if errors.Is(err, sql.ErrNoRows) {
        return nil, apperrors.NotFound("note not found").WithReason("NOTE_NOT_FOUND").WithDomain("notes").WithCause(err)
    }
    if err != nil {
        return nil, oops.With("note_id", id).Wrapf(err, "find note")
    }

    return note, nil
}
```

| oops, v0.5.1 | `AppError`, v0.6 |
|---|---|
| `.Tags(apperrors.ClassNotFound)` | the constructor, `apperrors.NotFound(...)` |
| `.Public("note not found")` | the constructor's message |
| `.Code("NOTE_NOT_FOUND")` | `.WithReason("NOTE_NOT_FOUND")` |
| `.In("notes")` | `.WithDomain("notes")` |
| `.Wrap(err)` | `.WithCause(err)` |
| `.With("note_id", id)`, for the log | wrap the result: `oops.With("note_id", id).Wrap(appErr)` |

A `Class*` constant left in the code does not compile. An oops error that was classified without one does: `oops.Code("NOT_FOUND").Errorf(...)` was a `NOT_FOUND` because its code is a canonical one, and is now `INTERNAL`.

### A code of your own in `apperrors.New`

`apperrors.New` with a code outside the canonical set used to answer 500 with that code and the message. It is now an opaque `INTERNAL`. Pick the canonical code and put your own in the reason.

Before:

```go compile=skip
return apperrors.New("NOTE_LOCKED", "note is locked by another editor")
```

After:

```go compile=decl
import apperrors "github.com/Vilsol/lakta/pkg/errors"

func locked() error {
    return apperrors.FailedPrecondition("note is locked by another editor").WithReason("NOTE_LOCKED")
}
```

`WithReason` and `WithDomain` are new. Assigning the `Reason` and `Domain` fields still works. There are constructors for every code now: `DeadlineExceeded`, `ResourceExhausted`, `Unimplemented`, `Aborted` and the new `Canceled` join the nine of v0.5.1.

### Builders return a copy

`WithField`, `WithMeta` and `WithCause` changed their receiver and returned it. They now return a copy and leave the receiver alone, which makes a package-level `AppError` safe to share. A call that drops the result compiles and does nothing.

Before:

```go compile=skip
appErr := apperrors.Validation("order is invalid")
for _, v := range violations {
    appErr.WithField(v.Field, v.Rule)
}
return appErr
```

After:

```go compile=decl
import apperrors "github.com/Vilsol/lakta/pkg/errors"

type violation struct{ Field, Rule string }

func invalidOrder(violations []violation) error {
    appErr := apperrors.Validation("order is invalid")
    for _, v := range violations {
        appErr = appErr.WithField(v.Field, v.Rule)
    }

    return appErr
}
```

### Native statuses

A `*fiber.Error`, a gRPC `status` error or a `*connect.Error` returned from a handler of its own transport still passes through, but only when it is the returned error itself. Wrapped with oops or `fmt.Errorf` it is now `INTERNAL` on every transport. In v0.5.1 a service without `errfiber` or `errgrpc` answered with the wrapped status, because fiber and grpc-go look for it under the wrap.

Before:

```go compile=skip
return nil, fmt.Errorf("get note %s: %w", id, status.Error(codes.NotFound, "note not found"))
```

After:

```go compile=decl
import (
    apperrors "github.com/Vilsol/lakta/pkg/errors"
    "github.com/samber/oops"
)

func noteNotFound(id string) error {
    return oops.With("note_id", id).Wrap(apperrors.NotFound("note not found"))
}
```

Native statuses are meant for third-party middleware. In your own handlers replace them with an `AppError`, which is the same answer on every transport and is logged with its cause.

### Handlers that wrote the error response

This still compiles and still works, and it is the pattern the v0.5.1 examples showed, so check for it: a fiber handler that answers a failure with `c.Status(500).JSON(fiber.Map{"error": err.Error()})` sends internal text to the client and returns `nil`, so the failure is never logged. Return the error instead.

Before:

```go compile=skip
resp, err := h.data.GetOrder(c.Context(), &v1.GetOrderRequest{Id: c.Params("id")})
if err != nil {
    return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": err.Error()})
}
```

After:

```go compile=skip
resp, err := h.data.GetOrder(c.Context(), &v1.GetOrderRequest{Id: c.Params("id")})
if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
    return apperrors.NotFound("order not found").WithCause(err)
}
if err != nil {
    return oops.Wrapf(err, "get order")
}
```

## Clients

### gRPC client

`WithTarget` and `WithInsecure` are removed setters. The client now has a pipeline of client slots (`lakta.ClientSlot`).

Before:

```go compile=skip
grpcclient.NewModule(
    grpcclient.WithName("data"),
    grpcclient.WithTarget("data:50051"),
    grpcclient.WithInsecure(true),
    grpcclient.WithClient(v1.NewDataServiceClient),
)

// reg is the *policy.Registry.
retry, err := resgrpc.NewUnaryClientInterceptor(reg, "upstream")
```

After:

```go compile imports="github.com/Vilsol/lakta/pkg/grpc/client,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/resilience/grpc"
grpcclient.NewModule(
    grpcclient.WithName("data"),
    func(c *grpcclient.Config) {
        c.Target = "data:50051"
        c.Insecure = true
    },
    grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("upstream")),
)
```

`grpcclient.WithClient` is unchanged. Five things act differently without a code change:

- Unary calls are capped by `max_deadline`, 30s by default. Set `max_deadline: 0` for no cap.
- The request ID of the request being served is sent as `x-request-id` metadata.
- `Config.DialOptions()` no longer includes telemetry. v0.5.1 put the otelgrpc stats handler there; v0.6 traces and measures calls from the module's telemetry slot, with lakta's own interceptors. A connection built by hand from `DialOptions()` has no telemetry unless the code adds some, such as `grpc.WithStatsHandler(otelgrpc.NewClientHandler())`.
- A call is one span and one measurement however often it is retried, where v0.5.1 recorded each attempt. The metric and its labels are new: see [Telemetry](#telemetry).
- A failed call returns an `*apperrors.DownstreamError` that wraps the gRPC status, instead of the status itself.

The last one changes what a handler answers when it returns the client's error. In v0.5.1 a gRPC handler that returned it passed the callee's code, message and details to its own caller. Now the error is this service's failure, not its answer: `UNAVAILABLE` when the callee's failure was transient, `INTERNAL` otherwise, from a handler of any transport.

Before:

```go compile=skip
note, err := s.notes.GetNote(ctx, req)
if status.Code(err) == codes.NotFound {
    return nil, status.Error(codes.NotFound, "note not found")
}
if err != nil {
    return nil, err // the notes service's status, message and details went to the caller
}
```

After:

```go compile=decl
import (
    "context"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
    "github.com/samber/oops"
)

type Note struct{ ID string }

// NotesClient stands in for a generated gRPC client.
type NotesClient interface {
    GetNote(ctx context.Context, id string) (*Note, error)
}

type Server struct{ notes NotesClient }

func (s *Server) GetNote(ctx context.Context, id string) (*Note, error) {
    note, err := s.notes.GetNote(ctx, id)
    if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
        return nil, apperrors.NotFound("note not found").WithCause(err)
    }
    if err != nil {
        return nil, oops.Wrapf(err, "get note") // UNAVAILABLE or INTERNAL for the caller
    }

    return note, nil
}
```

- `status.Code(err)` and `errors.As` still find the status under the `DownstreamError`, so code that branches with them keeps working. `status.Convert(err)` keeps the code and details, but its message is now the wrapper's text. `apperrors.DownstreamCode(err)` is the same check for every client.
- To keep passing the callee's answer on, as a gateway does, say so: `return nil, apperrors.Forward(err)`.
- An activity or job that returned the client's error is not affected, except for [Temporal retries](#temporal).

See [gRPC client](/lakta/modules/grpc-client/#client-pipeline) and [Calling other services](/lakta/modules/errors/#calling-other-services).

### Connect client

`WithBaseURL`, `WithMaxDeadline` and `WithTokenTimeout` are removed setters:

```go compile imports="time,github.com/Vilsol/lakta/pkg/http/connect/client"
connectclient.NewModule(
    connectclient.WithName("billing"),
    func(c *connectclient.Config) {
        c.BaseURL = "https://billing.internal"
        c.MaxDeadline = 10 * time.Second
    },
)
```

Its fixed interceptor is split into replaceable client slots. Tracing and metrics are lakta's own in place of otelconnect, with new metric names and labels (see [Telemetry](#telemetry)), and a telemetry setup that fails now fails startup instead of leaving the client without telemetry.

A failed call returns the same `*apperrors.DownstreamError` as the gRPC client. Returned from a handler it is `UNAVAILABLE` or `INTERNAL` as before. `connectclient.DownstreamCode` is gone: `apperrors.DownstreamCode` replaces it and returns an `apperrors.Code`, with `""` in place of `connect.CodeUnknown` for an error that is not a downstream failure.

Before:

```go compile=skip
if connectclient.DownstreamCode(err) == connect.CodeNotFound {
    return nil, apperrors.NotFound("invoice not found")
}
```

After:

```go compile=decl
import apperrors "github.com/Vilsol/lakta/pkg/errors"

func invoiceError(err error) error {
    if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
        return apperrors.NotFound("invoice not found").WithCause(err)
    }

    return err
}
```

### Plain HTTP calls

Nothing to migrate. `pkg/http/client` is a new module that provides an `*http.Client` with the same client slots. See [HTTP client](/lakta/modules/http-client/).

## Background jobs

The scheduler, the worker pool, the event bus and Temporal activities now run their work through a slot pipeline with a request ID, a failure log, panic recovery and an optional deadline. See [Background tasks](/lakta/core-concepts/pipeline/#background-tasks).

### Scheduler

`WithTimezone` is a removed setter. `WithJob` is unchanged for a `func(ctx context.Context) error`.

Before:

```go compile=skip
scheduler.NewModule(
    scheduler.WithTimezone("Europe/Riga"),
    scheduler.WithJob("cleanup", "0 3 * * *", cleanup),
)
```

After:

```go compile=decl imports="context,github.com/Vilsol/lakta/pkg/workers/scheduler"
func cleanup(ctx context.Context) error { return nil }

func newScheduler() *scheduler.Module {
    return scheduler.NewModule(
        func(c *scheduler.Config) { c.Timezone = "Europe/Riga" },
        scheduler.WithJob("cleanup", "0 3 * * *", cleanup),
    )
}
```

A job under `jobs` in configuration that has no handler registered with `WithJob` used to be skipped. It now fails startup and names the job.

### Worker pool and event bus

`bus.WithBufferSize` is a removed setter (`func(c *bus.Config) { c.BufferSize = 256 }`). Submitting, publishing and subscribing are unchanged.

A task submitted with `pool.SubmitResult` that fails is now logged by the pipeline as well as returned from `Get`.

### Temporal

`WithTarget`, `WithTaskQueue`, `WithNamespace`, `WithInsecure` and `WithEnabled` are removed setters. A v0.5.1 registrar is still accepted.

Before:

```go compile=skip
temporal.NewModule(
    temporal.WithTarget("temporal:7233"),
    temporal.WithTaskQueue("orders"),
    temporal.WithRegistrar(func(ctx context.Context, w worker.Worker) error {
        w.RegisterWorkflow(OrderWorkflow)
        w.RegisterActivity(UpdateOrderStatusActivity)
        return nil
    }),
)

func UpdateOrderStatusActivity(ctx context.Context, orderID string) error {
    client, err := do.Invoke[v1.DataServiceClient](lakta.GetInjector(ctx))
    // ...
}
```

After:

```go compile=skip
type Activities struct {
    data v1.DataServiceClient
}

func NewActivities(data v1.DataServiceClient) *Activities {
    return &Activities{data: data}
}

func (a *Activities) UpdateOrderStatus(ctx context.Context, orderID string) error {
    // use a.data
}

lakta.NewRuntime(
    // ...
    lakta.Provide(NewActivities),
    temporal.NewModule(
        func(c *temporal.Config) {
            c.Target = "temporal:7233"
            c.TaskQueue = "orders"
        },
        temporal.WithRegistrar(func(w worker.Worker, activities *Activities) {
            w.RegisterWorkflow(OrderWorkflow)
            w.RegisterActivity(activities)
        }),
    ),
)
```

- A workflow names a method of a registered struct through a nil pointer of its type: `var a *Activities` and then `workflow.ExecuteActivity(ctx, a.UpdateOrderStatus, orderID)`.
- With `enabled: false` the module now still registers its lazy `client.Client`, so services that only start workflows keep their dependency.
- `task_queue` is required only while the worker is enabled.
- The module's metrics gain a `lakta.instance` attribute, and so do the spans of the SDK's tracing interceptor.
- Activity executions are measured as `lakta.task.duration`, like every other background task: see [Telemetry](#telemetry).
- Tracing is installed once. v0.5.1 installed it on the client and on the worker, and the SDK then ran it twice for every activity and workflow, so the duplicate spans disappear.
- An activity's `AppError` now decides whether it is retried. With `NOT_FOUND`, `INVALID_ARGUMENT`, `VALIDATION`, `ALREADY_EXISTS`, `PERMISSION_DENIED`, `UNAUTHENTICATED`, `FAILED_PRECONDITION` or `UNIMPLEMENTED` the activity fails without another attempt; in v0.5.1 every error was retried until the retry policy gave up. The failure's type is the code (`NOT_FOUND`) instead of `AppError`, which matters to a `NonRetryableErrorTypes` list. Any other error is retried as before, and an error built with `temporal.NewApplicationError` is left alone. To get the old behaviour back, empty the slot: `temporal.ReplaceSlot(lakta.SlotErrorBoundary)`. See [Errors and retries](/lakta/modules/temporal/#errors-and-retries).

See [Temporal](/lakta/modules/temporal/).

## Tests

samber/do is gone from `pkg/testkit`, and a module's `Init` is not called directly because its signature carries its dependencies.

Before:

```go compile=skip
h := testkit.NewHarness(t)
testkit.WithProvider(h, func(do.Injector) (*slog.Logger, error) {
    return slog.New(slog.DiscardHandler), nil
})

m := bus.NewModule()
testza.AssertNoError(t, m.Init(h.Ctx()))

b, err := do.Invoke[*bus.Bus](h.Injector())
```

After:

```go compile=test imports="log/slog,github.com/Vilsol/lakta/pkg/events/bus,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/testkit"
h := testkit.NewHarness(t)
testkit.WithValue(h, slog.New(slog.DiscardHandler))

m := bus.NewModule()
if err := lakta.InitModule(h.Ctx(), m); err != nil {
    t.Fatal(err)
}

b, err := lakta.Invoke[*bus.Bus](h.Ctx())
if err != nil {
    t.Fatal(err)
}
_ = b
```

| v0.5.1 | v0.6 |
|---|---|
| `testkit.WithProvider(h, func(do.Injector) (T, error))` | `testkit.WithValue(h, v)`; for an interface, `testkit.WithValue[Iface](h, v)` |
| `testkit.SliceProvide(s, provider)` | `testkit.Mock(s, v)` |
| `h.Injector()`, `s.Injector()` | `lakta.Invoke[T](h.Ctx())`, `testkit.Get[T](s)` |
| `m.Init(h.Ctx())` | `lakta.InitModule(h.Ctx(), m)` |
| `lakta.WithInjector(ctx, do.New())` | `lakta.NewContext(ctx)` |

What acts differently in a test:

- `lakta.InitModule` validates the module's config before `Init`, as the runtime does. A test that built a module with a value its rules reject now gets that error.
- Config passed with `WithData` is loaded strictly. A key the module's struct has no field for fails `LoadConfig`.
- A required `Init` parameter nothing provides makes `InitModule` return an error matching `lakta.ErrUnmetDependency`. Register a double with `testkit.WithValue` first.
- `testkit.NewRuntimeHarness` and `Slice.Start` return once the runtime is ready or boot has failed, so sleeps that waited for startup can go.

See [Testing with testkit](/lakta/guides/testing/).

## Compiles but behaves differently

Nothing in this section is caught by the compiler.

### Startup errors that used to be silent

| What | v0.5.1 | v0.6 |
|---|---|---|
| A key in a module's block, or under a `config.Bind` path, that no field reads (file, environment variable or flag) | ignored | startup error with a did-you-mean hint |
| A value outside a declared set, a missing required value, a zero where zero is not usable | replaced by a default or passed to the library | startup error; see [Values that are now rejected](#values-that-are-now-rejected) |
| `lakta.Provide(ctx, provider)` left in a module | registered the provider | panics during `Init`: `constructor must be a function` |
| A type declared in `Provides()` and registered after `Init` | dependents found it once it was there | dependents fail: `declares it but did not provide it during Init` |
| A scheduler job in configuration without a `WithJob` handler | skipped | startup error |
| A failed telemetry setup on the Connect client | client without telemetry | startup error |

Two cases went the other way. A disabled actuator (the default) no longer ends the service: in v0.5.1 its `Start` returned immediately, which the runtime treats as a reason to shut down. A config section no module reads is only a warning.

### New defaults

| Where | New in v0.6 | To turn it off |
|---|---|---|
| fiber and gRPC servers | a request ID per request: `X-Request-Id` (fiber) or `x-request-id` metadata (gRPC) is accepted when it is a UUID or ULID, otherwise replaced by a new ULID; it is returned to the client and added to the context logger as `request_id` | `ReplaceSlot(SlotRequestID)` |
| fiber server | one `info` log line per finished request | `fiberserver.ReplaceSlot(fiberserver.SlotAccessLog)` |
| fiber server | `c.Bind()` validates `validate:"..."` struct tags | `fiberserver.ReplaceSlot(fiberserver.SlotValidate)` |
| gRPC server | request messages are validated against their protovalidate constraints | `grpcserver.ReplaceSlot(grpcserver.SlotValidate)` |
| fiber and gRPC servers | errors are rendered by the error boundary; see [Error responses](#error-responses) | `ReplaceSlot(SlotErrorBoundary)` |
| gRPC client | unary calls are cut off after `max_deadline`, 30s | `max_deadline: 0` |
| gRPC client | the request ID is forwarded as `x-request-id` | `grpcclient.ReplaceSlot(lakta.ClientSlotRequestID)` |
| scheduler | one `info` log line per job run | `scheduler.ReplaceSlot(lakta.SlotAccessLog)` |
| worker pool, event bus | a span and a `lakta.task.duration` measurement per task and per asynchronous delivery | `ReplaceSlot(lakta.SlotTelemetry)` on the module |
| Temporal | a `lakta.task.duration` measurement per activity execution | `temporal.ReplaceSlot(lakta.SlotTelemetry)` |
| every server | the module's own health endpoint (`health_path`, `health_check`) bypasses limits, deadline, auth and authz and is left out of the access log, the metrics and the traces | |

```go compile imports="github.com/Vilsol/lakta/pkg/grpc/client,github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/lakta"
fiberserver.NewModule(
    fiberserver.ReplaceSlot(fiberserver.SlotAccessLog), // no access log
    fiberserver.ReplaceSlot(fiberserver.SlotValidate),  // c.Bind() without validation
)

grpcserver.NewModule(
    grpcserver.ReplaceSlot(grpcserver.SlotValidate), // no protovalidate
)

grpcclient.NewModule(
    func(c *grpcclient.Config) { c.MaxDeadline = 0 },  // no cap on unary calls
    grpcclient.ReplaceSlot(lakta.ClientSlotRequestID), // do not forward the request ID
)
```

The built-ins per transport are listed under [Built-in defaults](/lakta/core-concepts/pipeline/#built-in-defaults).

### Shutdown takes five seconds longer

After `SIGTERM` or `SIGINT` a v0.5.1 service stopped accepting at once. A v0.6 service first reports not ready and keeps serving for a drain delay, `5s` by default, so that a load balancer has stopped routing to it by the time its listeners close. Then it stops and shuts down under the same 30-second deadline as before.

| | v0.5.1 | v0.6 |
|---|---|---|
| Time from the signal to the listeners closing | none | `drain_delay`, default `5s`; `0` under the `dev` and `test` profiles and without a config module |
| Longest possible shutdown | 30s | `drain_delay` + 30s |
| Readiness after the signal (management `/ready`, fiber `health_path`, gRPC health service) | unchanged until the listener closed | not ready at once: `503` with a `lifecycle` failure, `NOT_SERVING` |
| A request in flight on fiber or gRPC when the signal arrives | its context was cancelled, so its queries and downstream calls failed | runs to completion within the shutdown deadline |
| A second signal | ignored | skips the rest of the drain delay |
| `SyncCtx.RuntimeCtx()` | cancelled on the signal | never cancelled; `Start`'s own context says when to stop |

What to do:

- Raise `terminationGracePeriodSeconds` to more than the drain delay plus 30 seconds (`40` with the defaults) and remove a `preStop` sleep that was there for the same purpose. See [Graceful shutdown](/lakta/guides/deployment/#graceful-shutdown).
- Point liveness probes at the management server's `/health`. A probe on a `health_path` route or the gRPC health service now fails during the drain, which is right for readiness and wrong for liveness. A second `health` instance kept for liveness needs `drain_check: false`.
- Set the profile to `test` in tests that run a runtime with the config module (`config.WithProfile("test")` or `LAKTA_PROFILE=test`), and to `dev` for local runs, or set `modules.config.config.default.drain_delay: 0s`. Without a profile the service counts as production and each shutdown waits five seconds.
- A module of your own that relied on `RuntimeCtx()` being cancelled at shutdown must watch the context passed to its `Start` instead.

### The request context in handlers

In v0.5.1 fiber and gRPC handlers received the runtime context with the request's span. They now receive the request context, extended with the runtime's values.

- On gRPC, incoming metadata, the peer and the client's deadline are now visible in the handler's context.
- The context is cancelled when the request ends or the client goes away. A goroutine started in a handler with that context used to keep running until shutdown and is now cancelled with the request. Give work that must outlive the request `context.WithoutCancel(ctx)`.
- The context is no longer cancelled when the service is told to shut down: a request in flight then is allowed to finish. On gRPC it is cancelled if the call is still running at the shutdown deadline.
- `lakta.Invoke` and the context logger work as before.

### Error responses

This applies to a service that did not wire `errfiber` or `errgrpc` in v0.5.1.

| Returned from a handler | v0.5.1 | v0.6 |
|---|---|---|
| fiber: a plain `error` | 500, `text/plain`, the error text as the body | 500, `application/problem+json`, detail `internal error`; the text is only in the log |
| fiber: a `*fiber.Error` | its status, `text/plain` | its status, `application/problem+json` |
| fiber: a panic | 500 from fiber's handler | 500 problem+json |
| gRPC: a plain `error` | `UNKNOWN` with the error text | `INTERNAL` with the message `internal error` |
| gRPC: a `status` error | unchanged | unchanged |
| a `*fiber.Error` or a gRPC `status` error wrapped with oops or `fmt.Errorf` | the wrapped status | `INTERNAL` |
| gRPC: the error of a gRPC client call, returned as it is | the callee's status, message and details | `UNAVAILABLE` when the callee's failure was transient, `INTERNAL` otherwise |
| fiber: the error of `c.Bind()` for a body that does not parse | 500 with the parser's text | 400 `INVALID_ARGUMENT` |

Clients that match on `UNKNOWN`, read the error text or parse a plain-text body need to change. Return an `*apperrors.AppError` for errors a caller should see; see [Errors your code returns](#errors-your-code-returns) and [How errors are rendered](/lakta/core-concepts/pipeline/#how-errors-are-rendered).

A service that did wire them keeps its response format, and errors in the transport's own form are no longer flattened to `INTERNAL`:

| Returned from a handler | v0.5.1 with `errfiber` or `errgrpc` | v0.6 |
|---|---|---|
| fiber: a `*fiber.Error` other than a 404 or 405, such as `fiber.NewError(429)` | 500 `INTERNAL` | its own status |
| gRPC: a `status` error | `INTERNAL` with the message `internal error` | its own code and message |
| `context.DeadlineExceeded` | `INTERNAL` | `DEADLINE_EXCEEDED`, 504 on fiber |
| `context.Canceled` | `INTERNAL` | `CANCELED`, 499 on fiber |
| an oops error with a `Class*` tag or a canonical `Code()` | that code, with `Public()` as the message | `INTERNAL`; see [oops errors with a `Class*` tag](#oops-errors-with-a-class-tag) |
| `apperrors.New` with a code of your own | 500 with that code and the message | `INTERNAL` with the message `internal error` |
| an `INTERNAL` `AppError` with metadata or field violations | both sent | neither sent |
| the error of a gRPC client call, returned as it is | `INTERNAL` | `UNAVAILABLE` when the callee's failure was transient, `INTERNAL` otherwise |

The rows about oops, `apperrors.New` and `INTERNAL` apply to Connect as well, which had its boundary in v0.5.1. Two more things changed there: a cancelled call is `CANCELED` where it was `ABORTED`, and an `AppError` or a `*connect.Error` that wraps a context deadline or cancellation keeps its own code where it used to be re-labelled.

An `INTERNAL` answer is now opaque on every transport. In v0.5.1 gRPC and Connect sent the `ErrorInfo` reason and domain of an internal error, so an oops `Code()` and `In()` reached the client; now the reason is `INTERNAL` and nothing else is sent.

On fiber, problem+json gains the members `reason`, `domain` and `metadata`, which carry what `ErrorInfo` carries on gRPC and Connect.

Also:

- A custom `ErrorHandler` inside `fiberserver.WithDefaults(fiber.Config{...})` is no longer used. Pass it with `fiberserver.WithErrorHandler`.
- A rejection by a resilience policy is an `AppError` on every transport, so it is rendered with `ErrorInfo` or problem+json like any other answer: `RESOURCE_EXHAUSTED` (429) for a rate limit, a full bulkhead and the adaptive limiter, `UNAVAILABLE` (503) for an open circuit breaker, `DEADLINE_EXCEEDED` (504) for a policy timeout. In v0.5.1 a full bulkhead and the adaptive limiter were a 503 on fiber and `UNAVAILABLE` on gRPC, and `resgrpc` left an open circuit breaker and a policy timeout unclassified.
- On Connect, `WithSlot` on a slot with a built-in now adds to it instead of replacing it.
- A service whose telemetry collector is unreachable now exits 0 on SIGTERM, within the otel module's `shutdown_timeout` (default `5s`). In v0.5.1 it waited out the runtime's shutdown window and exited 1. Set `required: true` to keep a failed flush fatal.

### Log messages and fields

Update log queries and alerts that match on these.

| Source | v0.5.1 | v0.6 |
|---|---|---|
| gRPC access log | `finished call` with `grpc.service`, `grpc.method`, `grpc.code` (`OK`, `NotFound`), `grpc.time_ms` | `finished grpc call` with `procedure` (`/pkg.Service/Method`), `code` (`ok`, `not_found`), `duration_ms` |
| gRPC failed call | `grpc.error` on the access log line | a second line, `grpc call failed`, with `procedure`, `code`, `error_code` (the canonical code, `NOT_FOUND`), `error`; `error` level for a 5xx-class answer, `warn` otherwise |
| fiber access log | none | `finished http request` with `procedure` (`GET /users/:id`), `code` (the status), `duration_ms` |
| fiber failed request | none | `http request failed` with `procedure`, `code`, `error_code`, `error` |
| Connect failed call | `connect call failed` with `procedure`, `error_code` (the reason), `error_domain`, `error` | `connect call failed` with `procedure`, `code` (`not_found`), `error_code` (the canonical code), `error`; reason and domain are inside `error` |
| the `error` attribute of an `AppError`, on any line | the message as a string | a group: `message`, `code`, `reason`, `domain`, `meta`, `fields`, `cause` |
| scheduler | `scheduled job failed`, `scheduled job panicked` with `job` | `task failed`, `task panicked` with `kind` (`job`) and `task`; `finished task` per run with `code` and `duration_ms` |
| worker pool | `worker task failed`, `worker task panicked` | `task failed`, `task panicked` with `kind` (`pool`) and `task` (the pool name) |
| event bus, async handlers | `async event handler failed` with `event_type` | `task failed` with `kind` (`event`) and `task` (the event type) |
| runtime, bad config | `failed loading config for module` | `invalid config for module`; `Run` returns `invalid configuration: ...` |
| fiber and gRPC, every line logged with the request context | | gains `request_id` |

### Telemetry

Dashboards, alerts and trace queries built on v0.5.1 need to move: the instrumentation libraries (otelfiber, otelgrpc, otelconnect) are gone from every telemetry slot, and lakta's own instrumentation emits one set of metrics and attributes for all transports instead. [Telemetry](/lakta/reference/telemetry/) has the contract and ready-made queries.

**Metrics.** The names are as Prometheus exposes them.

| Module | v0.5.1 | v0.6 |
|---|---|---|
| fiber server | `http_server_request_duration_seconds` (with buckets `0, 5, 10, …` that made every quantile under five seconds meaningless), `http_server_active_requests`, `http_server_request_body_size_bytes`, `http_server_response_body_size_bytes` | `lakta_server_request_duration_seconds`, `lakta_server_active_requests`; body sizes are not recorded |
| gRPC server | `rpc_server_call_duration_seconds` | `lakta_server_request_duration_seconds`, `lakta_server_active_requests` |
| Connect server | `rpc_server_duration_milliseconds`, `rpc_server_request_size_bytes`, `rpc_server_response_size_bytes`, `rpc_server_requests_per_rpc`, `rpc_server_responses_per_rpc` | `lakta_server_request_duration_seconds` (seconds, not milliseconds), `lakta_server_active_requests`; sizes and message counts are not recorded |
| gRPC client | `rpc_client_call_duration_seconds`, one sample per attempt | `lakta_client_request_duration_seconds`, one sample per call, retries inside it. `rpc_client_call_duration_seconds` is still exported by a service with the Temporal module, and now holds only the Temporal SDK's calls to the Temporal server |
| Connect client | `rpc_client_duration_milliseconds`, `rpc_client_request_size_bytes`, `rpc_client_response_size_bytes`, `rpc_client_requests_per_rpc`, `rpc_client_responses_per_rpc` | `lakta_client_request_duration_seconds` |
| scheduler, worker pool, event bus, Temporal activities | none | `lakta_task_duration_seconds` |

**Labels.**

| v0.5.1 | On | v0.6 |
|---|---|---|
| `http_request_method` and `http_route` | fiber | `lakta_procedure` (`GET /orders/:id`) |
| `rpc_method` (`pkg.Service/Method`) | gRPC | `lakta_procedure` (`/pkg.Service/Method`, with the leading slash, as in the access log) |
| `rpc_service` and `rpc_method` (`Method`) | Connect | `lakta_procedure` (`/pkg.Service/Method`) |
| `http_response_status_code` (`404`), `error_type` | fiber | `lakta_code` (`NOT_FOUND`) |
| `rpc_response_status_code` (`NOT_FOUND`) | gRPC | `lakta_code` |
| `rpc_connect_rpc_error_code` (`not_found`, on errors only) or `rpc_grpc_status_code` (`5`), by the protocol the caller spoke | Connect | `lakta_code`, also `OK` on a success |
| `rpc_system_name`, `rpc_system` | gRPC, Connect | `lakta_transport` (`fiber`, `grpc`, `connect`, `http`) |
| `server_address` (the request's `Host` header), `url_scheme`, `network_protocol_name`, `network_protocol_version` | fiber | removed |
| `net_peer_name`, `net_peer_port` (the caller's address and port, a new series per connection) | Connect server | removed |
| `server_address`, `server_port` (the address the target resolved to, a new series per pod of the callee) | gRPC client | removed; `lakta_instance` names the client |
| `net_peer_name`, `net_peer_port` | Connect client | removed; `lakta_instance` names the client |
| | every server, client and task | `lakta_instance`, the module's instance name |

A query that selected failures by status has to choose what it means now. `lakta_code!="OK"` is every answer that was not a success, a caller's `NOT_FOUND` included; `lakta_code=~"INTERNAL|UNAVAILABLE|DEADLINE_EXCEEDED|UNIMPLEMENTED"` is the service's own faults, which is what the old `5..` and `error_type` selectors meant.

**What is measured.**

| What | v0.5.1 | v0.6 |
|---|---|---|
| fiber: a request turned away before its handler (401, 429) or matching no route | counted under route `/`, span `GET /` | counted under the route it was heading for; `GET (unmatched)` when there is none |
| the module's own health endpoint (fiber `health_path`, gRPC `health_check`) | measured and traced | neither |
| a gRPC client call that is retried | a span and a sample per attempt | one span, one sample |
| `OTEL_SEMCONV_STABILITY_OPT_IN` | switched the gRPC metric and attribute names | no effect |

**Spans.** Span names are unchanged on fiber, gRPC and Connect, apart from the two fiber cases above. The scheduler's span is named `job <name>` instead of `scheduler.job`, and its `job.name` attribute is `lakta.procedure`. Pool tasks and asynchronous event deliveries get a span of their own.

| Span attributes | v0.5.1 | v0.6 |
|---|---|---|
| every server, client and task span | | `lakta.transport` or `lakta.task.kind`, `lakta.procedure`, `lakta.code`, `lakta.instance`; `lakta.request_id` on server and task spans |
| fiber | `url.query`, `url.full`, `user_agent.original`, `server.address`, `client.address`, `network.*`, `enduser.id`, the body sizes, `error.type` | removed; `http.request.method`, `http.route`, `url.path`, `url.scheme` and `http.response.status_code` stay |
| gRPC | `rpc.system.name`, `rpc.method` (`pkg.Service/Method`), `rpc.response.status_code` (`NOT_FOUND`), `server.address` and `server.port` of the resolved peer | `rpc.system`, `rpc.service` and `rpc.method` (`Method`), `rpc.grpc.status_code` (the number); on the client `server.address` and `server.port` of the configured target |
| Connect | `rpc.system` `grpc` for callers speaking gRPC, `rpc.grpc.status_code` for them, `net.peer.name`, `net.peer.port`, a `message` event per message | `rpc.system` is always `connect_rpc`; `rpc.connect_rpc.error_code` on a failed call; the rest removed |

**Span status.**

| What | v0.5.1 | v0.6 |
|---|---|---|
| a log line at `ERROR` under a span | marked the span failed, with the log message as the description, even when the request then succeeded | no effect on the span |
| fiber: a handler error answered with a 4xx | an `exception` event on the span | none; the status is unset as before |
| a server span answered `INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED` or `UNIMPLEMENTED` | failed; the description and the recorded error differed per transport | failed, with the code as the description and the handler's error as an `exception` event, on every transport |
| a failed pool task or event handler | marked the submitting request's span failed, when that span was still open | marks its own span |

**Logs and traces.** These are changes of the slog module.

| What | v0.5.1 | v0.6 |
|---|---|---|
| a line logged under a recording span | copied into the span as a `log_record` event | copied only with `span_events: true` |
| `trace_id` and `span_id` on a line | only while the span was recording: missing under an unsampled span and after the span ended | under any valid span context |
| baggage members of the context | added to each line as attributes | not added |

To keep the events:

```yaml
modules:
  logging:
    slog:
      default:
        span_events: true
```

**Where telemetry goes.**

| What | v0.5.1 | v0.6 |
|---|---|---|
| the provider the fiber, gRPC and Connect modules reported to | the process-wide one only | the one in DI (the otel module's), the process-wide one without it |
| an otel instance with `global: false` | the servers and the gRPC and Connect clients went silent | they report through that instance |
| `otel.WithSetupFn` | DI held no-op providers, so cache, resilience, the scheduler and Temporal went silent | DI holds what the function installed process-wide |
| cache metrics without a `metric.MeterProvider` in DI | not recorded | recorded on the process-wide provider |
| the propagator | the process-wide one | `propagation.TextMapPropagator` from DI, which the otel module now provides |
| `/metrics` on the management server | Prometheus text format | also OpenMetrics, with exemplars, for a scraper that asks for it |
| `db_client_operation_duration_seconds`, `db_client_query_duration_seconds` | buckets `0, 5, 10, …` | boundaries in seconds, from `0.001` to `10` |
| pgx spans and metrics | no `lakta.instance`; the span of a statement was named after its whole SQL text | `lakta.instance` on all of them; the span is named `query <name>` |
| a service exporting under the default `service_name` | silent | one warning at startup |

A library can be put back in a slot, next to lakta's instrumentation with `WithSlot` or in its place with `ReplaceSlot`:

```go compile=skip
grpcserver.NewModule(
    grpcserver.ReplaceSlot(grpcserver.SlotTelemetry, otelgrpc.NewServerHandler()),
)
```

### Names in health checks

| What | v0.5.1 | v0.6 |
|---|---|---|
| pgx health check | `postgres` | `postgres-<instance>`, so `postgres-default` |

Cache, resilience-policy and Temporal metrics gain a `lakta.instance` attribute with the module's instance name. Their names are unchanged and listed under [Other instruments](/lakta/reference/telemetry/#other-instruments).

### Other changes

- pgx registers `*pgxpool.Pool` and `*sql.DB` during `Init` and connects in `StartAsync`. A constructor can hold the pool before the database is reachable; the first query still needs the connection.
- The actuator's config endpoint no longer masks everything under a key named `raw`. A value there is masked like any other, by the name of its key.
- Two modules that provide the same type, such as two pgx modules, used to fail with `DI: service ... has already been declared`. They now run side by side when they have different instance names, and code picks one with `lakta.Instances[T]` or `lakta.InvokeNamed`. See [Multi-instance Modules](/lakta/core-concepts/multi-instance/).
- fiber's health route is registered before the routers. A route of your own at the same path no longer shadows it.

## Renames and removals

### Renamed packages

Import paths are unchanged. Only the package name changed, so an import that already used the alias keeps compiling and an import without an alias needs its references renamed.

| Import path | v0.5.1 package name | v0.6 package name |
|---|---|---|
| `github.com/Vilsol/lakta/pkg/auth/fiber` | `fiber` | `authfiber` |
| `github.com/Vilsol/lakta/pkg/auth/grpc` | `grpc` | `authgrpc` |
| `github.com/Vilsol/lakta/pkg/errors/fiber` | `fiber` | `errfiber` |
| `github.com/Vilsol/lakta/pkg/errors/grpc` | `grpc` | `errgrpc` |
| `github.com/Vilsol/lakta/pkg/resilience/fiber` | `fiber` | `resfiber` |
| `github.com/Vilsol/lakta/pkg/resilience/grpc` | `grpc` | `resgrpc` |
| `github.com/Vilsol/lakta/pkg/validation/fiber` | `fiber` | `valfiber` |
| `github.com/Vilsol/lakta/pkg/validation/grpc` | `grpc` | `valgrpc` |

New modules, to `go get` when first used: `pkg/auth/authz` (`authz`), `pkg/http/client` (`httpclient`), `pkg/resilience/connect` (`resconnect`), `pkg/resilience/http` (`reshttp`).

### Renamed and replaced symbols

| v0.5.1 | v0.6 |
|---|---|
| `lakta.Provide[T](ctx, provider)` | return the value from `Init`, or `lakta.ProvideValue(ctx, v)`; for application values, `lakta.Provide(constructors...)` |
| `lakta.GetInjector(ctx)` with `do.Invoke[T]` | `lakta.Invoke[T](ctx)`, `lakta.MustInvoke[T](ctx)` |
| `lakta.WithInjector(ctx, do.New())` | `lakta.NewContext(ctx)` |
| `module.Init(ctx)` on a built-in module | `lakta.InitModule(ctx, module)` |
| `cfg.LoadFromKoanf(k, path)` on a built-in `Config` | `config.UnmarshalKoanf(&cfg, k, path)` |
| `config.Passthrough[T]` | `config.Native[T]` under the key `native` |
| `fiberserver.WithRouterCtx(fn)`, `fiberserver.RouterCtx` | `fiberserver.WithRouter(fn)` |
| `sql.Module.GetInstance(injector)` | a `*squirrel.StatementBuilderType` parameter |
| `connect.SlotOtel` | `connect.SlotTelemetry` |
| `connect.RequestID(ctx)` | `lakta.RequestID(ctx)` |
| `connectclient.DownstreamCode(err)`, a `connect.Code` | `apperrors.DownstreamCode(err)`, an `apperrors.Code` |
| `oops.Tags(apperrors.ClassNotFound)` and the other `apperrors.Class*` tags | the `AppError` constructor of that code, with `WithReason` and `WithDomain` |
| `apperrors.New("MY_CODE", msg)` | a canonical constructor with `.WithReason("MY_CODE")` |
| `connect.WithSlot(slot, factory)` to replace a built-in | `connect.ReplaceSlot(slot, factory)` |
| `authconnect.WithPublicProcedures(fn)` | `authconnect.WithPublic(fn)` |
| `authconnect.Authorizer` (`Slot`, `Mounted`) | `authz.Authorizer` (`Authorize`), or the `authz.Rules` table; see [Authorizers on Connect](#authorizers-on-connect) |
| `authfiber.New(reg, name)` | `authfiber.New(opts...)` in `SlotAuth` |
| `authfiber.Optional(reg, name)` | `authfiber.New(authfiber.WithOptional())` |
| `authgrpc.NewUnaryServerInterceptor(reg, name)`, `authgrpc.NewStreamServerInterceptor(reg, name)` | `authgrpc.New(opts...)` in `SlotAuth` |
| `resfiber.New(reg, name)` | `resfiber.New(name)` in `SlotLimits`, or `resfiber.Middleware(reg, name)` |
| `resgrpc.NewUnaryServerInterceptor(reg, name)` | `resgrpc.New(name)` in `SlotLimits` |
| `resgrpc.NewServerInHandle(reg, name)` | `grpcserver.WithTapHandle(resgrpc.NewServerInHandle(name))` |
| `resgrpc.NewUnaryClientInterceptor(reg, name)` | `resgrpc.NewClient(name)` in `lakta.ClientSlotResilience` |
| `testkit.WithProvider`, `testkit.SliceProvide` | `testkit.WithValue`, `testkit.Mock` |
| `Harness.Injector()`, `Slice.Injector()` | `lakta.Invoke[T](h.Ctx())`, `testkit.Get[T](s)` |
| `reflectcfg.Reflect(entries, modVersions)` | `reflectcfg.Reflect(entries)` |
| slog config key `global_default`, `slog.Config.GlobalDefault` | `global`, `slog.Config.Global` |

### Removed fields and helpers

| Symbol | What holds it now |
|---|---|
| `reflectcfg.ParseGoMod`, `reflectcfg.PassthroughDoc` | nothing; they served the passthrough docs |
| `apperrors.ClassNotFound` and the other twelve `apperrors.Class*` constants | nothing; an oops error is always `INTERNAL` |
| `fiberserver.Config.Raw`, `.ErrorHandler`, `.StructValidator`, `.RoutersCtx` | `Config.Native`, `Config.Slots` and `Config.Routers` |
| `grpcserver.Config.UnaryInterceptors`, `.StreamInterceptors` | `Config.Slots` |
| `connect.Config.ExtraInterceptors`, `.RequiredSlots` | `Config.Slots` |
| `Provides()` and `Dependencies()` on most built-in modules | derived from the `Init` signature; `lakta.WiringOf(m)` returns what a module requires and provides |

### Removed setters

Each of these assigned one field of the module's `Config`. Set the field in a `func(c *pkg.Config)` literal passed to `NewModule`.

| Package | Removed option → `Config` field |
|---|---|
| `spiffe` | `WithSocketPath` → `SocketPath`, `WithTrustDomain` → `TrustDomain` |
| `verifier` | `WithIssuers` → `Issuers` |
| `pgx` | `WithDSN` → `DSN`, `WithMaxOpenConns` → `MaxOpenConns`, `WithMinConns` → `MinConns`, `WithMaxConnLifetime` → `MaxConnLifetime`, `WithMaxConnIdleTime` → `MaxConnIdleTime`, `WithHealthCheckPeriod` → `HealthCheckPeriod`, `WithStatementTimeout` → `StatementTimeout`, `WithLogLevel` → `LogLevel`, `WithHealthCheck` → `HealthCheck`, `WithMigrationsRunOnStart` → `Migrations.RunOnStart` |
| `actuator` | `WithEnabled` → `Enabled`, `WithHost` → `Host`, `WithPort` → `Port` |
| `bus` | `WithBufferSize` → `BufferSize` |
| `grpcclient` | `WithTarget` → `Target`, `WithInsecure` → `Insecure` |
| `grpcserver` | `WithHost` → `Host`, `WithPort` → `Port`, `WithHealthCheck` → `HealthCheck` |
| `health` | `WithComponentName` → `ComponentName`, `WithComponentVersion` → `ComponentVersion` |
| `connect` | `WithHost` → `Host`, `WithPort` → `Port`, `WithH2C` → `H2C`, `WithReadTimeout` → `ReadTimeout`, `WithReadHeaderTimeout` → `ReadHeaderTimeout`, `WithReadMaxBytes` → `ReadMaxBytes`, `WithMaxHeaderBytes` → `MaxHeaderBytes`, `WithDefaultDeadline` → `DefaultDeadline`, `WithMaxDeadline` → `MaxDeadline`, `WithAllowGet` → `AllowGet`, `WithAllowedCallers` → `AllowedCallers`, `WithTrustedIPCallers` → `TrustedIPCallers`, `WithRequirePeerAuth` → `RequirePeerAuth` |
| `connectclient` | `WithBaseURL` → `BaseURL`, `WithMaxDeadline` → `MaxDeadline`, `WithTokenTimeout` → `TokenTimeout` |
| `fiberserver` | `WithHost` → `Host`, `WithPort` → `Port`, `WithHealthPath` → `HealthPath` |
| `management` | `WithHost` → `Host`, `WithPort` → `Port` |
| `slog` | `WithLevel` → `Level`, `WithLevels` → `Levels`, `WithFormat` → `Format`, `WithService` → `Service`, `WithVersion` → `Version` |
| `tint` | `WithTimeFormat` → `TimeFormat` |
| `otel` | `WithServiceName` → `ServiceName`, `WithServiceVersion` → `ServiceVersion`, `WithServiceNamespace` → `ServiceNamespace`, `WithEnvironment` → `Environment`, `WithEndpoint` → `Endpoint`, `WithProtocol` → `Protocol`, `WithInsecure` → `Insecure`, `WithHeaders` → `Headers`, `WithSampleRate` → `SampleRate`, `WithMetricInterval` → `MetricInterval`, `WithRuntimeInterval` → `RuntimeInterval`, `WithEnabled` → `Enabled`, `WithRequired` → `Required`, `WithSignals` → `Signals`, `WithExporters` → `Exporters` |
| `scheduler` | `WithTimezone` → `Timezone` |
| `temporal` | `WithTarget` → `Target`, `WithTaskQueue` → `TaskQueue`, `WithNamespace` → `Namespace`, `WithInsecure` → `Insecure`, `WithEnabled` → `Enabled` |
