# Changelog

All modules are versioned in lockstep; one entry per repo version.

## Unreleased

### Added
- Optional interfaces an `authz.Authorizer` may implement, so a custom authorizer needs no
  interceptor of its own. The plain forms (`AuthzInterceptor`, `AuthzUnaryServerInterceptor`,
  `AuthzStreamServerInterceptor`, `AuthzMiddleware`) honour the first two, `AuthzMiddleware`
  only the first.
  - `authz.ContextAuthorizer` (`AuthorizeContext`), on every server: called once `Authorize`
    has allowed the call, it may still refuse, and returns the context the handler runs with,
    for example carrying the principal it resolved. `Authorize` always runs, so an authorizer
    that embeds `authz.Rules` keeps its table in force.
  - `authz.MessageAuthorizer` (`AuthorizeMessage`), on gRPC and Connect: asked about the
    request message of a unary call and every message a streaming handler receives. A refused
    streamed message fails that receive and every later one, and the call ends with the
    refusal whatever the handler returns. fiber cannot ask it, since a fiber handler decodes
    its own body: `authfiber.WithAuthorizer` fails `Init` on a `MessageAuthorizer`.
  - `authconnect.MountedAuthorizer` (`MountedConnect`) and `authgrpc.MountedAuthorizer`
    (`MountedGRPC`): receive the services `WithAuthorizer` guards, descriptors included, at
    `Init`, before `Covers`; an error fails `Init`.

## 0.6.0

This release breaks wiring, module, config and middleware APIs. Upgrading from v0.5.1 is
covered step by step, with every removed option and renamed symbol, in the
[migration guide](https://vilsol.github.io/lakta/guides/migrating-to-06/)
(`docs/src/content/docs/guides/migrating-to-0.6.md`).

### Added
- Constructor injection: `lakta.Provide(constructors...)` builds application values at startup,
  and the options that host application code accept constructors (gRPC `WithService`, fiber
  `WithRouter`, Connect `WithService`/`WithHandler`, Temporal `WithRegistrar`, scheduler
  `WithJob`). `lakta.Optional[T]`, `lakta.Instances[T]`, `lakta.InvokeNamed`,
  `lakta.MustInvoke`, `lakta.NewContext` and `lakta.InitModule`.
- Named module instances: values are registered per instance name, so two instances of a
  module that provide the same type run side by side. `config.Base[C]`, `lakta.Disableable`
  and `Runtime.Ready()` for module authors.
- Strict, validated configuration: unknown keys, `required`/`enum` tags and `Validate()`
  methods are checked before any module initialises and reported together.
  `config.WithStrict()` also rejects sections no module reads.
- A `native` config block (`config.Native[T]`) exposes the remaining fields of a library's
  config struct on fiber, Connect, the management server, pgx, tint and Temporal.
- One request pipeline for fiber, gRPC and Connect: `WithSlot`, `ReplaceSlot` and
  `WithRequiredSlots` over a fixed order of slots, with built-in telemetry, request ID, access
  log, error rendering, panic recovery, deadline and validation. `apperrors.Mappers` maps
  foreign errors once for all transports; `lakta.RequestID` reads the request ID on any of them.
- The same slots around background work (`lakta.TaskMiddleware` on the scheduler, the worker
  pool, the event bus and Temporal activities) and around outbound calls (`lakta.ClientSlot` on
  the gRPC and Connect clients).
- New modules `pkg/http/client` (an `*http.Client` per instance), `pkg/resilience/http` and
  `pkg/resilience/connect`.
- Authorization on every server transport. The new module `pkg/auth/authz` has the
  `authz.Authorizer` interface and `authz.Rules`, a table from procedure to what its caller
  must hold (`Public`, `Authenticated`, `AnyScope`, `AllScopes`, `Role`, `Func`).
  `authfiber.WithAuthorizer`, `authgrpc.WithAuthorizer` and `authconnect.WithAuthorizer` take
  an authorizer or a constructor of one and fill the auth and authz slots from it; a server
  given a rule table fails to start while it serves a procedure without a rule.
  `grpcserver.WithMountedHook` and `fiberserver.WithMountedHook` report what a server serves
  and `connect.MountedService.Chained` whether the slots run for a mounted service;
  `authconnect.AuthzInterceptor` and its gRPC and fiber counterparts are the plain forms.
- gRPC keepalive settings, `default_deadline` on the gRPC and fiber servers and `max_deadline`
  on the gRPC server, `grpcserver.WithServerOptions`, `grpcserver.WithTapHandle` and
  `grpcclient.WithDialOptions`.
- One error vocabulary. An `*apperrors.AppError` is the only way to say what a caller should
  see; any other error a handler returns, oops errors included, is `INTERNAL` and goes to the
  log. `WithReason` and `WithDomain`, constructors for every code, the code `CANCELED` (499),
  `apperrors.CodeOf`, and `AppError.LogValue`, so a failure line shows the code, reason,
  metadata and cause.
- `*apperrors.DownstreamError`: what the gRPC and Connect clients return for a failed call,
  with the callee's answer as data. `apperrors.DownstreamCode` reads the callee's code and
  `apperrors.Forward` passes its answer on.
- problem+json carries `reason`, `domain` and `metadata`, as `ErrorInfo` does on gRPC and
  Connect. A request body fiber cannot parse is `INVALID_ARGUMENT` instead of a 500.
- Temporal activities: an `AppError` with a permanent code (`NOT_FOUND`, `INVALID_ARGUMENT`,
  ...) fails the activity without a retry, and the failure's type is the code.
- One telemetry contract, in the new module `pkg/telemetry`: every server, client and task
  runner emits `lakta.server.request.duration`, `lakta.server.active_requests`,
  `lakta.client.request.duration` or `lakta.task.duration` with the attributes
  `lakta.transport` (or `lakta.task.kind`), `lakta.procedure`, `lakta.code` and
  `lakta.instance`, and a span carrying the same. One query covers a service whatever it
  speaks; the reference page `reference/telemetry` lists names, labels and PromQL.
- Background tasks have metrics and spans: scheduler jobs, worker pool tasks, asynchronous
  event deliveries and Temporal activities are measured as `lakta.task.duration`.
- `lakta.ReportOutcome`, `lakta.WithOutcome` and `lakta.Outcome`, through which an error
  boundary tells the telemetry slot what the caller was answered; `lakta.RequestIDAttribute`
  (`lakta.request_id`), which `lakta.WithRequestID` sets on the current span;
  `apperrors.CodeFromHTTP` and `apperrors.Code.ServerFault`; `httpclient.WithProcedure` to name
  a plain HTTP call for telemetry.
- The otel module provides its `propagation.TextMapPropagator` through DI, gives
  `db.client.operation.duration` bucket boundaries in seconds, and warns once at startup when
  telemetry is exported under the default `service_name`.
- The slog module's `span_events` setting, which copies log lines into the current span.
- `/metrics` on the management server answers in the OpenMetrics format to a scraper that asks
  for it, which exposes the trace exemplars on histogram buckets.
- `mise run apidiff` writes `api-changes.txt`: every incompatible change to each module's exported
  API since its last release tag. CI runs `apidiff-check` and fails when the committed file is
  stale, so a breaking change merges only together with its line there.
- A drain phase at shutdown. After `SIGTERM` or `SIGINT` the service reports not ready, keeps
  serving for a drain delay and only then stops accepting, so a load balancer has stopped
  routing to it by the time its listeners close. `lakta.Lifecycle` (`Draining()`,
  `DrainStarted()`), which the runtime provides in DI, says when the service drains;
  `lakta.DrainDelay` carries the delay, which the config module provides from
  `modules.config.config.default.drain_delay` or `config.WithDrainDelay` (default `5s`, `0`
  under the `dev` and `test` profiles). A second signal skips the rest of the delay.
- The health module registers a `lifecycle` check that fails while the service drains, so the
  fiber `health_path` route, the gRPC health service and the management server's `/ready`
  turn not-ready together; `drain_check: false` exempts an instance used for liveness. The
  management server's `/ready` also answers `503` during the drain without a health module.
- The example's end-to-end test stops a service under load behind a prober that acts like a
  load balancer and requires that no routed request fails.
- `testkit.WithDrainDelay` and `testkit.WaitForClosed`, for tests of what a module does while
  the service drains.

### Changed
- The fiber server closes, at shutdown, a connection a client opened and never sent a request on.
  fasthttp waited for it until `read_timeout`, so a load balancer's pre-opened connection held
  every shutdown for 30 seconds.
- The request path is measured: benchmarks sit next to the code (`mise run bench`), the pieces lakta
  owns have allocation budgets as tests, and the per-request waste they exposed is removed (log
  attributes built with the level off, `errors.As` on success paths, copies in `FromError`).
- The otel module bounds its shutdown flush with `shutdown_timeout` (default `5s`) and no longer
  fails the exit when the collector is unreachable, unless `required` is set.
- The example services have an end-to-end test (`examples/microservices/e2e`), run by
  `mise run test-integration` together with new Temporal tests against a real dev server.
- **Breaking:** lakta's own instrumentation replaces otelfiber, otelgrpc and otelconnect in
  every telemetry slot. The metrics `http_server_*`, `rpc_server_*` and `rpc_client_*` and
  their labels (`http_route`, `rpc_method`,
  `http_response_status_code`, `rpc_response_status_code`, `rpc_connect_rpc_error_code`,
  `net_peer_name`, `server_address`, ...) are gone; the `lakta_*` series replace them, with
  the duration in seconds on every transport. Request and response sizes are no longer
  recorded. A library can still be put into a slot with `ReplaceSlot`.
- **Breaking:** the answer decides a span's status. A server span is marked failed only for a
  fault of the service (`INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED`, `UNIMPLEMENTED`), with
  the handler's error recorded on it; a client or task span for any failure. A log line at
  `ERROR` no longer marks the current span failed.
- **Breaking:** log lines are no longer copied into spans as `log_record` events unless the
  slog module's `span_events` is set, and baggage members are no longer added to log lines.
  `trace_id` and `span_id` are now on every line written under a valid span context, also
  under an unsampled span and after the span has ended.
- **Breaking:** span attributes follow one rule per protocol and leave out what a caller
  chooses or what may hold a secret: no query string, `Host` header, caller address or user
  name. The scheduler's span is `job <name>` instead of `scheduler.job`.
- **Breaking:** the module's own health endpoint (fiber `health_path`, gRPC `health_check`) is
  neither measured nor traced. A gRPC client call that is retried is one span and one
  measurement instead of one per attempt.
- Every module takes its tracer provider, meter provider and propagator from DI and falls back
  to the process-wide ones: an otel instance with `global: false`, and `otel.WithSetupFn`, no
  longer silence part of the modules. The cache module reports to the process-wide meter
  provider when none is in DI, where it used to report nowhere.
- **Breaking:** a module's `Init` signature is its dependency declaration. `lakta.Module` is
  `Shutdown` only, every built-in module's `Init` has its own parameters and results, and tests
  drive it with `lakta.InitModule`.
- **Breaking:** unknown config keys, values outside a declared set and zeros a library used to
  replace are startup errors. fiber's passthrough keys move under `native`; slog's
  `global_default` is `global`.
- **Breaking:** the add-on packages are named `authfiber`, `authgrpc`, `errfiber`, `errgrpc`,
  `resfiber`, `resgrpc`, `valfiber` and `valgrpc` (import paths unchanged) and are built with
  `New(opts...)` for a slot. `connect.WithSlot` appends instead of replacing, `connect.SlotOtel`
  is `SlotTelemetry`, `connect.RequestID` is `lakta.RequestID`.
- **Breaking:** `authconnect.Authorizer` is replaced by `authz.Authorizer`: an authorizer
  implements `Authorize(ctx, procedure)` instead of supplying an interceptor (`Slot`) and a
  hook (`Mounted`), and `authconnect.WithAuthorizer` takes one or a constructor of one.
- **Breaking:** fiber and gRPC servers render errors, validate requests, assign request IDs
  and (fiber) write an access log by default; their handlers receive the real request context.
  The gRPC access and failure logs and the scheduler, pool and bus failure logs have new
  messages and field names.
- **Breaking:** gRPC client unary calls are capped by `max_deadline` (30s) and forward the
  request ID.
- **Breaking:** the three server boundaries classify a returned error the same way. An oops
  error is always `INTERNAL` (the `Class*` tags and the canonical-`Code()` rule are gone), a
  native status passes through only when returned bare, and a cancelled request is `CANCELED`
  on every transport (it was `INTERNAL` on fiber and gRPC and `ABORTED` on Connect).
- **Breaking:** the error of a gRPC client call returned from a handler is `UNAVAILABLE` or
  `INTERNAL`; the callee's status is no longer forwarded from a gRPC handler unless the handler
  calls `apperrors.Forward`.
- **Breaking:** the `AppError` builders (`WithField`, `WithMeta`, `WithCause`) return a copy
  instead of changing the receiver.
- **Breaking:** `apperrors.New` with a code outside the canonical set is `INTERNAL`; use
  `WithReason`. An `INTERNAL` answer sends no reason, domain, metadata or field violations.
- **Breaking:** resilience rejections are `AppError`s on every transport, and a full bulkhead
  or an exceeded adaptive limiter is `RESOURCE_EXHAUSTED` (429) instead of `UNAVAILABLE`.
- The failure lines `grpc call failed`, `connect call failed` and `http request failed` share
  their fields: `procedure`, `code`, `error_code` and `error`.
- The microservices example and the documentation follow the one rule for errors: handlers
  return an `AppError` or a wrapped failure and never write an error response.
- The pgx health check is named `postgres-<instance>`; pgx provides its pool during `Init`.
  A disabled actuator no longer shuts the service down at boot.
- **Breaking:** shutdown takes `drain_delay` longer (`5s` by default, outside the `dev` and
  `test` profiles): the 30-second shutdown deadline starts when the delay ends. Set
  `terminationGracePeriodSeconds` above the two together; a `preStop` sleep is no longer needed.
- **Breaking:** readiness endpoints answer not-ready from the shutdown signal on, not from the
  moment the listener closes. A liveness probe must not point at one.
- **Breaking:** `SyncCtx.RuntimeCtx()` is never cancelled. A request in flight on the fiber or
  gRPC server when the service is told to stop is no longer cancelled with the runtime context
  and runs to completion within the shutdown deadline. The context passed to `Start` is
  cancelled after the drain delay instead of on the signal.
- **Breaking:** the config module has a config section of its own
  (`modules.config.config.default`) and its `Init` also returns a `lakta.DrainDelay`; the
  `Init` of the health and management modules takes `lakta.Optional[*lakta.Lifecycle]`.

### Removed
- `github.com/samber/do/v2`, and with it `lakta.Provide[T](ctx, provider)`, `lakta.GetInjector`,
  `lakta.WithInjector`, `testkit.WithProvider`, `testkit.SliceProvide` and the `Injector()`
  accessors.
- 72 `WithXxx` options that only set one config field; set the field in a `func(*Config)`
  literal.
- `config.Passthrough`, the per-module `Config.LoadFromKoanf` methods,
  `fiberserver.WithRouterCtx`, `sql.Module.GetInstance`, `reflectcfg.ParseGoMod`, and the
  per-kind auth and resilience constructors (`authgrpc.NewUnaryServerInterceptor`,
  `resgrpc.NewUnaryClientInterceptor` and their siblings).
- The `apperrors.Class*` oops tags and `connectclient.DownstreamCode` (now
  `apperrors.DownstreamCode`).
- The dependencies on `github.com/gofiber/contrib/v3/otel`, `connectrpc.com/otelconnect` and
  `github.com/remychantenay/slog-otel`, and on otelgrpc in the gRPC modules (the Temporal
  module keeps it for its connection to the Temporal server).

## 0.5.x

### Added
- `connect.WithRequiredSlots`: `Init` fails when a listed interceptor slot is empty, or when a
  handler is mounted outside the slot chain (a `WithHandler` entry or a non-protobuf path).
- `authconnect.WithAuthorizer`: one option wires the auth slot, the authz slot and the
  mounted-service hook from an authorizer (with its optional `IsPublic`).

### Changed
- Split the framework into per-package modules. Import paths are unchanged
  (`pkg/` retained); integrations are now installed as separate modules so
  consumers pull only the dependencies they use.

### Known limitations
- Modules using `pkg/health` (which wraps `hellofresh/health-go`) inherit
  health-go's bundled optional checker modules (pgx, grpc, …) in their *module*
  graph / `go.sum`, even though those packages are never compiled into your
  binary. This is a property of health-go, not the split; the package graph
  stays isolated (verified by `mise run verify-isolation`).
