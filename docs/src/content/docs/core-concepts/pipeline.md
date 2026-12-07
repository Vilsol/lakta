---
title: Request Pipeline
description: The slot model shared by server transports, background tasks and clients for telemetry, error handling, limits, deadlines and auth.
---

Every server transport (`pkg/http/fiber`, `pkg/grpc/server`, `pkg/http/connect`) runs cross-cutting behaviour in **slots**: named positions in a fixed outer to inner order. The order is the same on all three and does not depend on the order options are written in, so auth always runs inside the error boundary and limits always run before auth.

The same model covers the work a service starts itself and the calls it makes: see [Background tasks](#background-tasks) and [Outbound calls](#outbound-calls).

The slot names and the list type live in `pkg/lakta` (`lakta.Slot`, `lakta.Slots`). Each transport re-exports the constants, so application code writes `fiberserver.SlotAuth`, `grpcserver.SlotAuth` or `connect.SlotAuth`.

## Slots

A request passes through the slots from top to bottom and then reaches the handler.

| Slot | What belongs there |
|---|---|
| `SlotTelemetry` | Tracing and metrics instrumentation |
| `SlotRequestID` | Assigning or propagating the request identifier |
| `SlotAccessLog` | One log line per finished request |
| `SlotErrorBoundary` | Rendering errors raised further in as the transport's error response |
| `SlotRecovery` | Turning a panic further in into an error |
| `SlotLimits` | Load shedding, rate limits and other admission control |
| `SlotDeadline` | Bounding how long the request may run |
| `SlotAuth` | Authenticating the caller |
| `SlotAuthz` | Deciding whether the authenticated caller may make this request |
| `SlotValidate` | Validating the request message |
| `SlotUser` | Anything application-specific; the innermost position |

## Filling slots

All three transports have the same three options with the same meaning:

| Option | Effect |
|---|---|
| `WithSlot(slot, v)` | Append `v` to the slot, after its built-in default and anything appended before |
| `ReplaceSlot(slot, vs...)` | Discard the slot's built-in default and everything appended so far, and use `vs` instead; with no values the slot is empty |
| `WithRequiredSlots(slots...)` | Fail `Init`, naming the slot, when a listed slot ends up empty |

The add-on packages have the same shape on each transport, so a service that speaks more than one is configured the same way three times:

```go compile imports="github.com/Vilsol/lakta/pkg/auth/connect,github.com/Vilsol/lakta/pkg/auth/fiber,github.com/Vilsol/lakta/pkg/auth/grpc,github.com/Vilsol/lakta/pkg/grpc/server,github.com/Vilsol/lakta/pkg/http/connect,github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/resilience/connect,github.com/Vilsol/lakta/pkg/resilience/fiber,github.com/Vilsol/lakta/pkg/resilience/grpc"
fiberserver.NewModule(
    fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New()),
    fiberserver.WithSlot(fiberserver.SlotLimits, resfiber.New("api")),
)

grpcserver.NewModule(
    grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New()),
    grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New("api")),
)

connect.NewModule(
    connect.WithSlot(connect.SlotAuth, authconnect.New()),
    connect.WithSlot(connect.SlotLimits, resconnect.New("api")),
)
```

Limits run before auth in all three modules although auth is written first.

| Concern | Fiber | gRPC | Connect |
|---|---|---|---|
| Authentication ([auth](/lakta/modules/auth/)) | `authfiber.New(opts...)` | `authgrpc.New(opts...)` | `authconnect.New(opts...)` |
| Limits ([resilience](/lakta/modules/resilience/)) | `resfiber.New(policy, opts...)` | `resgrpc.New(policy, opts...)` | `resconnect.New(policy, opts...)` |
| Error boundary ([errors](/lakta/modules/errors/)) | `errfiber.New(opts...)` | `errgrpc.New(opts...)` | `connect.NewErrorBoundary(mappers)` |
| Validation ([validation](/lakta/modules/validation/)) | `valfiber.New(opts...)` | `valgrpc.New(opts...)` | `connect.NewValidation(validator)` |

The last two rows are built in; the functions are there for `ReplaceSlot`.

## What a slot accepts

`v` is either a value native to the underlying library or a constructor of one.

| Transport | Native value |
|---|---|
| Fiber | a `fiber.Handler` middleware; `SlotErrorBoundary` also takes a `fiber.ErrorHandler` and `SlotValidate` a `fiber.StructValidator` |
| gRPC | a `grpcserver.Interceptors` pair, a `grpc.UnaryServerInterceptor` or a `grpc.StreamServerInterceptor`; `SlotTelemetry` also takes a `stats.Handler` |
| Connect | a `connectrpc.com/connect` `Interceptor` |

A constructor is a function that returns one of those, optionally followed by an `error`. It may take a `context.Context`; every other parameter is resolved from DI when the module initializes:

```go compile=decl
import (
    "github.com/gofiber/fiber/v3"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
    fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
)

type Tenants struct{ known map[string]bool }

func newTenantCheck(tenants *Tenants) fiber.Handler {
    return func(c fiber.Ctx) error {
        if !tenants.known[c.Get("X-Tenant")] {
            return apperrors.PermissionDenied("unknown tenant")
        }
        return c.Next()
    }
}

func newHTTPServer() *fiberserver.Module {
    return fiberserver.NewModule(
        fiberserver.WithSlot(fiberserver.SlotAuthz, newTenantCheck),
    )
}
```

- The constructor's parameter types become dependencies of the server module. The module is initialized after their providers wherever it is listed, and a type nothing provides fails startup before any module initializes. `lakta.Optional[T]` marks a dependency the constructor can do without.
- A constructor error fails `Init`. A constructor that returns nil adds nothing to the slot, and so does a nil `v`.
- A value that is neither native to the transport nor a constructor of one panics at the call site, before anything starts.

## Several entries in one slot

A slot holds a list. Entries run in the order they were added, after the slot's built-in default. Here a request is authenticated by a JWT or, failing that, by an API key:

```go compile=decl
import (
    "github.com/gofiber/fiber/v3"

    authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
    "github.com/Vilsol/lakta/pkg/auth/verifier"
    apperrors "github.com/Vilsol/lakta/pkg/errors"
    fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
)

type APIKeys struct{ valid map[string]bool }

// Runs after the JWT entry: a request with a verified token is already
// authenticated, any other request needs a known API key.
func newAPIKeyAuth(keys *APIKeys) fiber.Handler {
    return func(c fiber.Ctx) error {
        if _, ok := verifier.PrincipalFrom(c.Context()); ok {
            return c.Next()
        }
        if !keys.valid[c.Get("X-API-Key")] {
            return apperrors.Unauthenticated("authentication required")
        }
        return c.Next()
    }
}

func newHTTPServer() *fiberserver.Module {
    return fiberserver.NewModule(
        fiberserver.WithSlot(fiberserver.SlotAuth, authfiber.New(authfiber.WithOptional())),
        fiberserver.WithSlot(fiberserver.SlotAuth, newAPIKeyAuth),
    )
}
```

The same applies to any slot: two `resfiber.New(...)` entries in `SlotLimits` apply a global limiter and then a second policy.

## Replacing or emptying a built-in

`ReplaceSlot` with values swaps what the slot holds; without values it leaves the slot empty.

```go compile imports="github.com/Vilsol/lakta/pkg/http/fiber,github.com/Vilsol/lakta/pkg/validation/fiber"
fiberserver.NewModule(
    // A struct validator that reads `rule:"..."` tags instead of the built-in one.
    fiberserver.ReplaceSlot(fiberserver.SlotValidate, valfiber.New(valfiber.WithTagName("rule"))),
    // Nothing in the slot: no tracing or metrics middleware.
    fiberserver.ReplaceSlot(fiberserver.SlotTelemetry),
)
```

Options for the same slot apply in the order written: `ReplaceSlot` drops a `WithSlot` that came before it, and a `WithSlot` after it appends to the replacement.

## Required slots

`WithRequiredSlots` is for slots the service must not run without. If a listed slot holds nothing once every constructor has run, `Init` fails with `required pipeline slots are empty: auth`.

```go compile imports="github.com/Vilsol/lakta/pkg/auth/grpc,github.com/Vilsol/lakta/pkg/grpc/server"
grpcserver.NewModule(
    grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New()),
    grpcserver.WithRequiredSlots(grpcserver.SlotAuth),
)
```

This catches an auth entry removed by a refactor, a `ReplaceSlot` that emptied the slot, and a constructor that returned nil. gRPC and Connect check more than emptiness: see [gRPC server](/lakta/modules/grpc-server/#required-slots) and [Connect](/lakta/modules/connect/#required-slots).

## Built-in defaults

Each transport seeds some slots. Everything else is empty until an option fills it.

| Slot | Fiber | gRPC | Connect |
|---|---|---|---|
| `SlotTelemetry` | a server span and the `lakta.server.*` metrics per request | the same per call, a stream counted once | the same per call, a stream counted once |
| `SlotRequestID` | `X-Request-Id` accepted or generated | `x-request-id` metadata accepted or generated | `X-Request-Id` accepted or generated |
| `SlotAccessLog` | one log line per finished request | one log line per finished call | one log line per finished call |
| `SlotErrorBoundary` | problem+json error handler | gRPC status with `errdetails` | Connect error with `errdetails` |
| `SlotRecovery` | panic to an error | panic to `INTERNAL` | panic to `INTERNAL` |
| `SlotLimits` | | | |
| `SlotDeadline` | `default_deadline` on the request context | `default_deadline` and `max_deadline` on unary calls | `default_deadline` and `max_deadline` on unary calls |
| `SlotAuth` | | | |
| `SlotAuthz` | | | |
| `SlotValidate` | struct validator behind `c.Bind()` | protovalidate on request messages | protovalidate on request messages |
| `SlotUser` | | | |

`SlotAuth` and `SlotAuthz` have no built-in; the auth add-ons fill them. `authfiber.New()`, `authgrpc.New()` or `authconnect.New()` in `SlotAuth` verifies the caller's token. The add-on's `WithAuthorizer` fills both slots from one authorizer, such as a rule table, and fails startup while a served procedure has no rule: see [Authorization](/lakta/modules/auth/#authorization).

The telemetry slot emits the same metrics and attributes on all three, so one query covers a service whatever it speaks: [Telemetry](/lakta/reference/telemetry/) lists them. The module's own health endpoint is left out of it, as it is left out of the access log.

Transport-specific details are on the module pages: [HTTP (Fiber)](/lakta/modules/http/#request-pipeline), [gRPC server](/lakta/modules/grpc-server/#interceptor-pipeline), [Connect](/lakta/modules/connect/#interceptors).

## How errors are rendered

Handlers and slot entries return plain Go errors. The entry in `SlotErrorBoundary` decides once what the caller is told, by the same rules on every transport. The first row that matches wins:

| Returned from further in | The caller is told |
|---|---|
| an `*apperrors.AppError` (`pkg/errors`) anywhere in the error chain | that error: its code, message, reason, domain, metadata and field violations |
| the transport's own native error, returned as it is: a `*fiber.Error`, a gRPC `status` error, a `*connect.Error` | that status and message, unchanged |
| an error a [mapper](#mapping-foreign-errors) recognises | the `AppError` the mapper returns |
| an `*apperrors.DownstreamError`, the failure of a call to another service | `UNAVAILABLE` when the callee's failure was transient, `INTERNAL` otherwise |
| an error that holds `context.DeadlineExceeded` or `context.Canceled` | `DEADLINE_EXCEEDED` or `CANCELED` |
| anything else, an [oops](https://github.com/samber/oops) error included | `INTERNAL` |

- **An `AppError` wins over what caused it.** `apperrors.Unavailable("db is slow").WithCause(ctx.Err())` is `UNAVAILABLE`, whether or not the context ran out.
- **A native error passes only when it is the returned error itself.** A third-party middleware or interceptor that answers with `fiber.NewError(429, ...)` or `status.Error(codes.ResourceExhausted, ...)` keeps its status without knowing about `AppError`, and so does the router's own 404. Wrapped by anything (`fmt.Errorf` with `%w`, oops, a `DownstreamError`) it is the failure of some other call, not this service's answer, and falls to the rows below.
- **`INTERNAL` is opaque.** The caller gets the code and the message `internal error`, and no reason, domain, metadata or field violations, whatever the error carried. An `AppError` whose code is not one of the `apperrors.Code*` constants is `INTERNAL` too.
- **A panic is `INTERNAL`.** `SlotRecovery` turns it into an error that carries the panic value and the stack, whatever was passed to `panic`.

[Errors](/lakta/modules/errors/) covers which error to return.

### On the wire

| | Fiber | gRPC | Connect |
|---|---|---|---|
| Format | `application/problem+json` (RFC 9457) | a gRPC status | a Connect error |
| Code | `status` and `code` | the status code | the error code |
| Message | `detail` | the status message | the error message |
| Reason, domain, metadata | `reason` (left out when it equals `code`), `domain`, `metadata` | `errdetails.ErrorInfo`, always attached | `errdetails.ErrorInfo`, always attached |
| Field violations | `invalid_params` | `errdetails.BadRequest` | `errdetails.BadRequest` |
| `DEADLINE_EXCEEDED` | 504 | `DeadlineExceeded` | `deadline_exceeded` |
| `CANCELED` | 499 | `Canceled` | `canceled` |
| A native error | problem+json with its status and message; `code` is derived from the status | the status as returned: no `ErrorInfo` is added | the error as returned: no `ErrorInfo` is added |

The HTTP status and gRPC code of every code are listed under [Codes](/lakta/modules/errors/#codes).

On gRPC and Connect the boundary renders what is raised inside it, so the telemetry, request ID and access log slots see the rendered error. On fiber the boundary is the app's error handler: it renders an error after it has left the whole pipeline, including a router's own 404.

Either way the boundary tells the telemetry slot what it answered and why (`lakta.ReportOutcome`): the canonical code and the error as the handler returned it. The request's metric and span carry that code on every transport, and the span of an `INTERNAL` answer has the cause the caller was not shown. A span is marked failed only for an answer that is the service's fault; the rule is under [Status](/lakta/reference/telemetry/#status).

### The failure log line

The boundary logs each failed request once, in the same fields on every transport:

| Field | Value |
|---|---|
| message | `http request failed`, `grpc call failed` or `connect call failed` |
| level | `ERROR` when the answer's HTTP status is 500 or above, `WARN` otherwise |
| `procedure` | as in the access log: `GET /users/:id`, `/notes.v1.Notes/Get` |
| `code` | the transport's code as the access log spells it: the HTTP status on fiber (`404`), the status name on gRPC and Connect (`not_found`) |
| `error_code` | the code of the answer: `NOT_FOUND`, `INTERNAL` |
| `error` | the returned error with everything the response leaves out: an `AppError`'s message, reason, metadata and cause, an oops error's context and stack |

A panic is logged by this line, with its value and stack, and by no other.

The line carries the `trace_id` and `span_id` of the request. It does not mark the request's span as failed, at either level, and it is copied into the span only when the slog module's [`span_events`](/lakta/modules/logging/#logs-and-traces) is on.

### Mapping foreign errors

`apperrors.Mappers` is a list of functions that recognise an error that did not originate in the application (a driver sentinel, a library's error type) and say which `AppError` it stands for. Provide one through DI and the built-in boundary of every transport consults it before falling back to `INTERNAL`:

```go compile=decl
import (
    "database/sql"
    "errors"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
    "github.com/Vilsol/lakta/pkg/lakta"
)

func newMappers() *apperrors.Mappers {
    return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
        if errors.Is(err, sql.ErrNoRows) {
            return apperrors.NotFound("not found"), true
        }
        return nil, false
    })
}

func run() error {
    return lakta.NewRuntime(
        lakta.Provide(newMappers),
        // config, logging, the server modules...
    ).Run()
}
```

A handler can now return the driver's error as it is, and the caller gets a 404 or `NOT_FOUND` instead of an internal error. Mappers are asked in the order given; an error that already is an `*AppError` never reaches them. The mapped error keeps the original as its cause unless the mapper set one.

## Background tasks

Work a service starts itself has no transport around it: a scheduled job, a function handed to a worker pool, an event delivered to an asynchronous handler, a workflow activity. The modules that run such work put the same slots around it, with the same three options, and one entry type for all of them:

```go compile=skip
type TaskMiddleware func(ctx context.Context, task lakta.Task, next func(context.Context) error) error
```

`lakta.Task` says what is running: its `Kind` (`lakta.TaskJob`, `TaskPool`, `TaskEvent` or `TaskActivity`), its `Name` (the job, the pool, the event type, the activity) and the module `Instance`. A middleware is written once and used wherever it is needed:

```go compile imports="context,github.com/Vilsol/lakta/pkg/events/bus,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/workers/pool,github.com/Vilsol/lakta/pkg/workers/scheduler,github.com/Vilsol/lakta/pkg/workflows/temporal"
audit := func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
    err := next(ctx)
    // record task.Kind, task.Name and err
    return err
}

scheduler.NewModule(scheduler.WithSlot(lakta.SlotUser, audit))
pool.NewModule(pool.WithSlot(lakta.SlotUser, audit))
bus.NewModule(bus.WithSlot(lakta.SlotUser, audit))
temporal.NewModule(temporal.WithSlot(lakta.SlotUser, audit))
```

As on a server, an entry may instead be a constructor returning the middleware, with its parameters resolved from DI. Task modules use the `lakta.Slot` constants directly; the slots that only make sense for a request (`SlotAuth`, `SlotAuthz`, `SlotValidate`) are empty and stay available.

| Slot | Scheduler | Worker pool | Event bus | Temporal activities |
|---|---|---|---|---|
| `SlotTelemetry` | a span and `lakta.task.duration` per run | a span and `lakta.task.duration` per task | a span and `lakta.task.duration` per delivery | `lakta.task.duration` per execution; the span is the SDK tracing interceptor's, outside the pipeline |
| `SlotRequestID` | a new ID per run | the submitter's ID, or a new one | the publisher's ID, or a new one | the ID of the request that started the workflow, or a new one |
| `SlotAccessLog` | `finished task` per run | | | |
| `SlotErrorBoundary` | `task failed` or `task panicked` with the cause | the same | the same | an `AppError`'s code decides whether the activity is retried; the SDK logs the failure |
| `SlotRecovery` | panic to an error | panic to an error | panic to an error | empty: the SDK recovers |
| `SlotDeadline` | `default_deadline` | `default_deadline` | `default_deadline` | empty: activities have their own timeouts |

A task has no caller to render an error for, so its boundary logs the failure with its cause and hands the error back to the module. Its span is marked failed for any error, and its `lakta.code` is the code that error would be answered with. A pool task or an event delivery gets a span of its own in the trace of the request that started it, which is live while the task runs even though the request's span has ended. The request ID is what ties a task's log lines to the request that caused it: a handler that submits a pool task, publishes an event or starts a workflow passes its ID along, and work nothing started gets a fresh one from `lakta.NewRequestID`.

Two kinds of work are deliberately outside this pipeline. A synchronous event handler runs inside `Publish` and returns its error to the publisher, so the publisher's own pipeline already covers it. Workflow code must be deterministic, so no general middleware can run around it; temporal's native interceptors do that (`temporal.WithWorkerInterceptor`).

Details per module: [scheduler and worker pool](/lakta/modules/workers/#task-pipeline), [event bus](/lakta/modules/events/#delivery-pipeline), [temporal](/lakta/modules/temporal/#activity-pipeline).

## Outbound calls

The calls a service makes have a pipeline of their own, with a shorter list of slots (`lakta.ClientSlot`) and the same three options on every client module:

| Slot | Meant for |
|---|---|
| `ClientSlotTelemetry` | Tracing and metrics |
| `ClientSlotRequestID` | Forwarding the request identifier to the callee |
| `ClientSlotErrorMapping` | Turning the callee's failure into the error the caller sees |
| `ClientSlotResilience` | Retries, circuit breakers |
| `ClientSlotDeadline` | Bounding one attempt |
| `ClientSlotAuth` | Credentials for one attempt |
| `ClientSlotUser` | Anything application-specific; the innermost position |

The order carries a rule that is easy to get wrong by hand: resilience is outside the deadline and the credentials, so every attempt of a retried call gets its own deadline and a fresh token.

```go compile imports="github.com/Vilsol/lakta/pkg/grpc/client,github.com/Vilsol/lakta/pkg/http/client,github.com/Vilsol/lakta/pkg/http/connect/client,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/resilience/connect,github.com/Vilsol/lakta/pkg/resilience/grpc,github.com/Vilsol/lakta/pkg/resilience/http"
grpcclient.NewModule(
    grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient("billing")),
)

connectclient.NewModule(
    connectclient.WithSlot(lakta.ClientSlotResilience, resconnect.NewClient("billing")),
)

httpclient.NewModule(
    httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient("billing")),
)
```

An entry is native to the client's library, or a constructor returning one: a `grpcclient.Interceptors` pair or a single gRPC client interceptor, a `connect.Interceptor`, or an `httpclient.Middleware` (`func(http.RoundTripper) http.RoundTripper`).

| Slot | gRPC client | Connect client | HTTP client |
|---|---|---|---|
| `ClientSlotTelemetry` | a client span and `lakta.client.request.duration` per call, the trace context in the metadata | the same, the trace context in the headers | the same; a call lasts until the response body is closed |
| `ClientSlotRequestID` | `x-request-id` metadata | `X-Request-Id` | `X-Request-Id` |
| `ClientSlotErrorMapping` | a failed call becomes an `*apperrors.DownstreamError` | the same | only a call that got no response does; a response is never an error |
| `ClientSlotResilience` | | | |
| `ClientSlotDeadline` | `max_deadline` on unary calls | `max_deadline` | `max_deadline` |
| `ClientSlotAuth` | | the token chosen per call | |
| `ClientSlotUser` | | | |

With these defaults a request ID accepted by any server transport follows every call the handler makes, and a call without a deadline of its own is cut off after `max_deadline` (30 seconds unless configured).

Telemetry is the outermost slot on every client, outside resilience: a call that is retried is one span and one measurement, and its code is the error the caller finally got. The metric is the same on all three and is described in [Telemetry](/lakta/reference/telemetry/).

Details per module: [gRPC client](/lakta/modules/grpc-client/#client-pipeline), [Connect client](/lakta/modules/connect/#client-pipeline), [HTTP client](/lakta/modules/http-client/#pipeline).

## What the defaults cost

Every default runs on every request, so each is measured. Allocations per request are exact; the times are from one desktop machine and only show proportion. Each row drives the transport in memory, with no collector configured, so telemetry runs on the no-op provider.

| One request or call | Library alone | lakta defaults | Defaults without the telemetry slot |
|---|---|---|---|
| fiber, `GET` with a route parameter | 2 allocations, 0.2 µs | 33, 3.1 µs | 24, 2.0 µs |
| Connect, unary | 28, 1.8 µs | 49, 5.0 µs | 43, 4.0 µs |
| gRPC, unary, client and server together | 150, 17 µs | 195, 25 µs | 187, 25 µs |
| gRPC client, unary, with its server | 151, 17 µs | 186, 21 µs | 178, 20 µs |
| Connect client, unary, with its server | 68, 4.3 µs | 90, 6.0 µs | 84, 5.5 µs |
| HTTP client, one round trip over a stub | 1, 0.03 µs | 22, 1.1 µs | 12, 0.6 µs |
| A worker-pool task submitted from a request | 0, 0.2 µs | 10, 0.8 µs | 6, 0.5 µs |
| A scheduled job run | 0 | 18, 1.5 µs | 15, 1.2 µs |

What stands out:

- **Telemetry costs 6 to 10 allocations per request or call**, the same code on every transport: starting and ending a span, plus the call's own bookkeeping. The labels of a measurement are built once per procedure and code and reused, and a span's attributes are set only when the span records. With a real SDK that samples the request out it costs one allocation more; a sampled request about ten more. The instrumentation libraries lakta used before cost 20 to 60 allocations before anything was exported.
- **The request ID costs more than telemetry**, at 13 to 15 allocations: generating or checking the ID, the response header, and giving the request's logger the `request_id` attribute.
- **Access log, error boundary, recovery, deadline and validation cost almost nothing on a request that succeeds.** The access log formats one line; with the log level above `info` it builds nothing.
- **A failed request costs more than a successful one**, since it is rendered and logged with its cause: about 10 more allocations on fiber and gRPC, 30 on Connect.
- **On fiber, naming a request by its route pattern scans the routes in order**, like fiber's own router: about 0.5 µs for an early route and 1.3 µs for the fiftieth.

The numbers come from benchmarks kept next to the code: `mise run bench` runs them all, and `mise run bench Request` runs those whose name matches. The pieces lakta owns also have allocation budgets, written as ordinary tests (`TestAllocBudget…`), so a change that makes the request path allocate more fails the normal test run.

## Writing an add-on

An add-on is a function that returns a constructor. The constructor declares what it needs as parameters, so the application passes the add-on to `WithSlot` and lists the module providing those dependencies anywhere in the runtime.

```go compile=decl
import (
    "context"

    "google.golang.org/grpc"
    "google.golang.org/grpc/metadata"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
)

// Keys comes from DI: the application or a module of the add-on provides it.
type Keys struct{ valid map[string]bool }

// Interceptors has the fields of grpcserver.Interceptors, so the add-on does
// not have to import the server module.
type Interceptors = struct {
    Unary  grpc.UnaryServerInterceptor
    Stream grpc.StreamServerInterceptor
}

// New returns a constructor for grpcserver.WithSlot(grpcserver.SlotAuth, ...).
func New(header string) any {
    return func(keys *Keys) Interceptors {
        check := func(ctx context.Context) error {
            md, _ := metadata.FromIncomingContext(ctx)
            if v := md.Get(header); len(v) == 0 || !keys.valid[v[0]] {
                return apperrors.Unauthenticated("authentication required")
            }
            return nil
        }

        return Interceptors{
            Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
                if err := check(ctx); err != nil {
                    return nil, err
                }
                return next(ctx, req)
            },
            Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
                if err := check(ss.Context()); err != nil {
                    return err
                }
                return next(srv, ss)
            },
        }
    }
}
```

The application wires it with `grpcserver.WithSlot(grpcserver.SlotAuth, apikey.New("x-api-key"))`.

- Return `any` from the add-on function and the native type from the constructor: a `fiber.Handler` for fiber, a unary and stream pair for gRPC, a `connect.Interceptor` for Connect.
- Fail by returning an `*apperrors.AppError` or the transport's native status. The error boundary renders both; the add-on writes no response itself.
- On gRPC and Connect, cover streaming RPCs as well as unary ones. An entry in `SlotAuth` or `SlotAuthz` that covers only one kind fails `Init`.
- To let an application pass a dependency explicitly, add an option that binds it and return a constructor without that parameter. The built-in add-ons do this with `WithRegistry`.
