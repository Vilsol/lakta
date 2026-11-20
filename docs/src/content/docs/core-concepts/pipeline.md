---
title: Request Pipeline
description: The slot model every server transport shares for telemetry, error rendering, limits, auth and validation.
---

Every server transport (`pkg/http/fiber`, `pkg/grpc/server`, `pkg/http/connect`) runs cross-cutting behaviour in **slots**: named positions in a fixed outer to inner order. The order is the same on all three and does not depend on the order options are written in, so auth always runs inside the error boundary and limits always run before auth.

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

    fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
)

type Tenants struct{ known map[string]bool }

func newTenantCheck(tenants *Tenants) fiber.Handler {
    return func(c fiber.Ctx) error {
        if !tenants.known[c.Get("X-Tenant")] {
            return fiber.NewError(fiber.StatusForbidden, "unknown tenant")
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
| `SlotTelemetry` | otelfiber middleware | otelgrpc stats handler | otelconnect interceptor |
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

Transport-specific details are on the module pages: [HTTP (Fiber)](/lakta/modules/http/#request-pipeline), [gRPC server](/lakta/modules/grpc-server/#interceptor-pipeline), [Connect](/lakta/modules/connect/#interceptors).

## How errors are rendered

Handlers and slot entries return plain Go errors. The entry in `SlotErrorBoundary` renders whatever is returned from further in, once, in the transport's wire format:

| Returned error | Rendered as |
|---|---|
| an `*apperrors.AppError` (`pkg/errors`) | its code, message, field violations and metadata: problem+json on fiber, a status with `errdetails` on gRPC and Connect |
| the transport's native status: a `*fiber.Error`, a gRPC `status` error, a `*connect.Error` | that status and message, unchanged |
| anything else | offered to the [mappers](#mapping-foreign-errors); an [oops](https://github.com/samber/oops) error is classified by its `Class*` tag or its code; the rest is an opaque `INTERNAL` whose message and cause stay in the log |

Because a native status passes through, a third-party middleware or interceptor that answers with `fiber.NewError(429, ...)` or `status.Error(codes.ResourceExhausted, ...)` keeps its status without knowing about `AppError`.

On gRPC and Connect, a native status wrapped in an oops error is treated as the failure of a downstream call, not as this service's answer, and falls into the last row.

An exceeded context deadline is rendered as `DEADLINE_EXCEEDED` on every transport (HTTP 504 on fiber).

On gRPC and Connect the boundary renders what is raised inside it, so the telemetry, request ID and access log slots see the rendered error. On fiber the boundary is the app's error handler: it renders an error after it has left the whole pipeline, including a router's own 404.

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
