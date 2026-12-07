---
title: Microservices Example
description: Walkthrough of the examples/microservices setup — data service, orchestrator, and API gateway.
---

The `examples/microservices/` directory contains a three-service food-ordering system that demonstrates real-world Lakta usage end-to-end.

```
examples/microservices/
├── data/          # PostgreSQL-backed gRPC service for all entities
├── orchestrator/  # Temporal worker + gRPC facade for order workflows
└── api/           # Fiber HTTP gateway — translates REST to gRPC calls
```

A shared `lakta.yaml` at the root provides config for all three services.

## data service

Owns the PostgreSQL database and exposes a gRPC API for CRUD operations on restaurants, customers, orders, and menus.

```go
lakta.NewRuntime(
    config.NewModule(
        config.WithConfigDirs(".", "./config"),
        config.WithArgs(os.Args[1:]),
    ),
    tint.NewModule(),
    slog.NewModule(),
    otel.NewModule(),
    health.NewModule(),
    management.NewModule(management.WithName("data")),
    pgx.NewModule(pgx.WithName("main"), pgx.WithMigrations(migrationsFS)),
    sql.NewModule(),
    lakta.Provide(newErrorMappers),
    grpcserver.NewModule(
        grpcserver.WithService(&v1.DataService_ServiceDesc, NewServer),
    ),
)
```

The `sql` module wraps the pgx connection in a `*squirrel.StatementBuilderType` and registers it in DI. `WithService` is given the constructor `NewServer`; the gRPC module calls it at startup with the statement builder, and handlers read it from the struct:

```go
type DataServer struct {
    v1.UnimplementedDataServiceServer

    db *squirrel.StatementBuilderType
}

func NewServer(db *squirrel.StatementBuilderType) *DataServer {
    return &DataServer{db: db}
}

func (s *DataServer) ListRestaurants(ctx context.Context, req *v1.ListRestaurantsRequest) (*v1.ListRestaurantsResponse, error) {
    rows, err := s.db.
        Select("id", "name", "cuisine_type", "address", "created_at", "COUNT(*) OVER() as total_count").
        From("restaurants").
        OrderBy("created_at DESC").
        Limit(req.Limit).
        Offset(req.Offset).
        QueryContext(ctx)
    if err != nil {
        return nil, oops.Wrapf(err, "failed to query database")
    }
    // ...
}
```

Every handler wraps a failed query with oops and returns it. That is an internal failure: the caller is told `INTERNAL` and the log gets the wrapped error with its stack. A row that does not exist is not a failure, though, and `newErrorMappers` says so once for the whole service instead of in each handler:

```go
func newErrorMappers() *apperrors.Mappers {
    return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
        if errors.Is(err, stdsql.ErrNoRows) {
            return apperrors.NotFound("not found"), true
        }

        return nil, false
    })
}
```

The gRPC server finds the `*apperrors.Mappers` in DI and asks it before it falls back to `INTERNAL`, so `GetRestaurant` for an unknown id answers `NOT_FOUND` while its code stays `return nil, oops.Wrapf(err, "failed to get restaurant")`.

The service also has a `migrate` subcommand that applies the embedded migrations without starting the runtime. It builds a DI context by hand with `lakta.NewContext(context.Background())`, initializes only the config module with `lakta.InitModule`, loads the pgx config block with `config.UnmarshalKoanf`, and calls `pgx.RunMigrations`.

## orchestrator service

Runs a Temporal worker for `SingleOrderWorkflow` and exposes a gRPC `WorkflowService` that triggers workflows. It also connects to the data service as a gRPC client so activities can update order status.

```go
lakta.NewRuntime(
    config.NewModule(
        config.WithConfigDirs(".", "./config"),
        config.WithArgs(os.Args[1:]),
    ),
    tint.NewModule(),
    slog.NewModule(),
    otel.NewModule(),
    health.NewModule(),
    management.NewModule(management.WithName("orchestrator")),
    grpcclient.NewModule(
        grpcclient.WithName("data"),
        grpcclient.WithClient(v1.NewDataServiceClient),
    ),
    lakta.Provide(NewActivities),
    temporal.NewModule(
        temporal.WithRegistrar(func(w worker.Worker, activities *Activities) {
            w.RegisterWorkflow(SingleOrderWorkflow)
            w.RegisterActivity(activities)
        }),
    ),
    grpcserver.NewModule(
        grpcserver.WithService(&v1.WorkflowService_ServiceDesc, NewServer),
    ),
)
```

Three constructors are wired here. `NewActivities` takes the data client registered by the gRPC client module, the Temporal registrar takes the resulting `*Activities`, and `NewServer` takes the Temporal `client.Client`:

```go
// Activities holds what the activities need, injected once at startup.
type Activities struct {
    data v1.DataServiceClient
}

func NewActivities(data v1.DataServiceClient) *Activities {
    return &Activities{data: data}
}

// Activity calls back into the data service
func (a *Activities) UpdateOrderStatus(ctx context.Context, orderID string, orderStatus v1.OrderStatus) error {
    // Carries the request_id of the HTTP request that placed the order.
    slox.Info(ctx, "updating order status", slog.String("order_id", orderID), slog.String("status", orderStatus.String()))

    _, err := a.data.UpdateOrderStatus(ctx, &v1.UpdateOrderStatusRequest{
        OrderId:   orderID,
        NewStatus: orderStatus,
    })
    if err != nil {
        if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
            return apperrors.NotFound("order not found").WithCause(err)
        }

        return oops.With("order_id", orderID).Wrapf(err, "failed to update order status")
    }

    return nil
}

type WorkflowServer struct {
    v1.UnimplementedWorkflowServiceServer

    temporal client.Client
}

func NewServer(temporal client.Client) *WorkflowServer {
    return &WorkflowServer{temporal: temporal}
}

// gRPC handler triggers a workflow
func (s *WorkflowServer) StartOrderWorkflow(ctx context.Context, req *v1.StartOrderWorkflowRequest) (*v1.StartOrderWorkflowResponse, error) {
    _, err := s.temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
        ID:        fmt.Sprintf("order-sequence-workflow-%s", req.GetOrderId()),
        TaskQueue: taskQueue,
    }, SingleOrderWorkflow, req.GetOrderId())
    if err != nil {
        return nil, oops.With("order_id", req.GetOrderId()).Wrapf(err, "failed to start order workflow")
    }
    // ...
}
```

The activity logs through the context it is given. The Temporal module carries the request ID of the call that started the workflow into every activity, so this line, the api service's access log and the data service's log of the update all share one `request_id`.

The activity's error decides whether Temporal runs it again. The gRPC client reports the data service's failure as an `*apperrors.DownstreamError`; returned as it is, the activity is retried, which is right when the data service is down. A missing order will not appear on a later attempt, so the activity answers that case with a `NOT_FOUND` of its own, and the Temporal module turns an `AppError` with a permanent code into a non-retryable failure. See [Errors and retries](/lakta/modules/temporal/#errors-and-retries).

## api service

An HTTP gateway that receives REST requests and fans out to both the data and orchestrator gRPC services.

```go
lakta.NewRuntime(
    config.NewModule(
        config.WithConfigDirs(".", "./config"),
        config.WithArgs(os.Args[1:]),
    ),
    tint.NewModule(),
    slog.NewModule(),
    otel.NewModule(),
    health.NewModule(),
    management.NewModule(management.WithName("api")),
    grpcclient.NewModule(
        grpcclient.WithName("data"),
        grpcclient.WithClient(v1.NewDataServiceClient),
    ),
    grpcclient.NewModule(
        grpcclient.WithName("orchestrator"),
        grpcclient.WithClient(v1.NewWorkflowServiceClient),
    ),
    lakta.Provide(newHandlers),
    fiberserver.NewModule(
        func(c *fiberserver.Config) {
            c.ReadTimeout = 30 * time.Second
            c.WriteTimeout = 30 * time.Second
        },
        fiberserver.WithRouter(registerRoutes),
    ),
)
```

The function literal sets code defaults for two config keys of the fiber module; `read_timeout` or `write_timeout` in `lakta.yaml` would override them.

`lakta.Provide(newHandlers)` builds the handlers from both gRPC clients, and the router receives them as a parameter:

```go
type handlers struct {
    data     v1.DataServiceClient
    workflow v1.WorkflowServiceClient
}

func newHandlers(data v1.DataServiceClient, workflow v1.WorkflowServiceClient) *handlers {
    return &handlers{data: data, workflow: workflow}
}

func registerRoutes(app *fiber.App, h *handlers) {
    app.Get("/restaurants", h.getRestaurants)
    app.Post("/orders", h.postOrder)
    // ...
}
```

Routes call both gRPC clients. For example, placing an order writes to the data service then triggers the orchestrator workflow:

```go
func (h *handlers) postOrder(c fiber.Ctx) error {
    // ...
    resp, err := h.data.CreateOrder(c.Context(), &v1.CreateOrderRequest{...})
    if err != nil {
        return oops.Wrapf(err, "failed to create order")
    }

    if _, err := h.workflow.StartOrderWorkflow(c.Context(), &v1.StartOrderWorkflowRequest{
        OrderId: resp.GetOrder().GetId(),
    }); err != nil {
        return oops.With("order_id", resp.GetOrder().GetId()).Wrapf(err, "failed to start order workflow")
    }

    return c.Status(fiber.StatusOK).JSON(fiber.Map{
        "order": resp.GetOrder(),
        "items": resp.GetItems(),
    })
}
```

No handler writes an error response. A failed downstream call is returned, wrapped with oops for the log, and the fiber module renders it as `application/problem+json`: `503 UNAVAILABLE` when the callee's failure was transient, `500 INTERNAL` otherwise. The callee's own code and message are not passed on.

Where the callee's answer is one this service's caller should hear, the handler reads it with `apperrors.DownstreamCode` and answers in its own words:

```go
func (h *handlers) getRestaurant(c fiber.Ctx) error {
    id, err := uuidParam(c, "id")
    if err != nil {
        return err
    }

    resp, err := h.data.GetRestaurant(c.Context(), &v1.GetRestaurantRequest{
        Id: id,
    })
    if err != nil {
        if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
            return apperrors.NotFound("restaurant not found").WithReason("RESTAURANT_NOT_FOUND").WithCause(err)
        }

        return oops.Wrapf(err, "failed to get restaurant")
    }

    return c.Status(fiber.StatusOK).JSON(fiber.Map{
        "restaurant": resp.GetRestaurant(),
    })
}
```

Input the caller got wrong is answered here, before any other service is asked. The data service keys its tables by UUID, and Postgres rejects anything else with an error the data service can only report as `INTERNAL`. So every route with an `:id` reads it through `uuidParam`:

```go
func uuidParam(c fiber.Ctx, name string) (string, error) {
    id, err := uuid.Parse(c.Params(name))
    if err != nil {
        return "", apperrors.Validation("malformed path parameter").WithField(name, "uuid").WithCause(err)
    }

    return id.String(), nil
}
```

`postOrder` has three such errors. It returns the error of `c.Bind().Body(o)` as it is: the fiber module answers `400 INVALID_ARGUMENT` for a body that does not parse and `400 VALIDATION` for one that fails a `validate:"required,uuid"` tag on the order's IDs. And it returns `apperrors.Validation(...).WithField("items[0].menu_item_id", "not on the menu")` for an item the restaurant does not sell.

## A missing restaurant, end to end

`GET /restaurants/<an id that does not exist>` passes through all of it:

1. The data service's query returns `sql.ErrNoRows`. The handler wraps it with oops and returns it; the mapper turns it into `NOT_FOUND`. The gRPC status carries `NOT_FOUND` and the message `not found`, and the data service logs `grpc call failed` at `warn` with the wrapped driver error.
2. The api service's gRPC client returns an `*apperrors.DownstreamError` whose code is `NOT_FOUND`.
3. `getRestaurant` sees that code and returns its own `apperrors.NotFound("restaurant not found")`, with the downstream error as the cause.
4. The fiber module answers `404` with `code: NOT_FOUND` and `detail: restaurant not found`, and logs `http request failed` at `warn` with the message, the code, the reason and the cause.

Had the handler returned the downstream error without looking at it, the answer would be a `500` with the detail `internal error`: another service's `NOT_FOUND` is not this service's answer unless the handler says so. The rule the example follows is on the [Error Handling](/lakta/modules/errors/) page.

## Shared config (lakta.yaml)

```yaml
modules:
  otel:
    otel:
      default:
        service_name: "microservices-demo"

  logging:
    slog:
      default:
        level: "debug"
    tint:
      default:
        time_format: "2006-01-02T15:04:05.000Z07:00"

  health:
    health:
      default:
        component_name: "microservices-demo"
        component_version: "v1.0.0"

  grpc:
    server:
      default:
        host: "0.0.0.0"
        port: 50051
        health_check: true
    client:
      data:
        target: "localhost:50051"
        insecure: true
      orchestrator:
        target: "localhost:50052"
        insecure: true

  http:
    fiber:
      default:
        host: "0.0.0.0"
        port: 8080
        health_path: "/health"
    # /health, /ready and /metrics, one instance per service.
    management:
      api:
        port: 9101
      data:
        port: 9102
      orchestrator:
        port: 9103

  db:
    pgx:
      main:
        dsn: "postgres://postgres:foo@localhost:5432/postgres?sslmode=disable"
        max_open_conns: 25
        log_level: "info"
        health_check: true

  workflows:
    temporal:
      default:
        target: "localhost:7233"
        task_queue: "EXAMPLE_ORCHESTRATOR_QUEUE"
        namespace: "default"
        insecure: true
```

Because the file is shared, each service finds blocks in it that none of its modules read: the api service has no pgx or Temporal module, for example. Every service logs one warning at startup listing those sections (`config sections no module in this service reads`). That is expected here, and the reason [`config.WithStrict()`](/lakta/core-concepts/configuration/#sections-no-module-reads), which turns the warning into a startup error, is not used in this example. Keys inside a block a service does read are still checked strictly: a misspelled key under `modules.http.fiber.default` stops the api service.

## Metrics

Each service runs a [management server](/lakta/modules/management/) with `/health`, `/ready` and `/metrics`. Its instance is named after the service, because the three share one config file and each needs a port of its own: `9101` for api, `9102` for data, `9103` for the orchestrator.

The three services speak HTTP, gRPC and Temporal, and expose the same series, told apart by labels:

| Service | Series | Labels |
|---|---|---|
| api | `lakta_server_request_duration_seconds` | `lakta_transport="fiber"`, `lakta_procedure="POST /orders"` |
| api | `lakta_client_request_duration_seconds` | `lakta_transport="grpc"`, `lakta_instance="data"`, `lakta_procedure="/example.v1.DataService/CreateOrder"` |
| data | `lakta_server_request_duration_seconds` | `lakta_transport="grpc"`, `lakta_procedure="/example.v1.DataService/CreateOrder"` |
| orchestrator | `lakta_task_duration_seconds` | `lakta_task_kind="activity"`, `lakta_procedure="UpdateOrderStatus"` |

Every one has a `lakta_code` label, `OK` or the canonical error code. The queries in [Telemetry](/lakta/reference/telemetry/#queries) work on all three without change.

## End-to-end test

`examples/microservices/e2e` runs the example as a system: it builds the three binaries, starts them as processes against a real Postgres and a Temporal dev server, and talks to the api service over HTTP. It checks what a unit test of one module cannot:

- an order placed over HTTP is driven to `READY` by the workflow;
- the `X-Request-Id` of that request is on the log lines of all three services, including the one logged inside each activity;
- errors arrive as `application/problem+json` with the codes described above, a malformed ID or body is a `400`, and a stopped data service is a `503 UNAVAILABLE` that names no address;
- a workflow started for an order that does not exist fails after one activity attempt, with the failure type `NOT_FOUND`;
- every request has one `finished http request` line and a failed one also has `http request failed` with the cause;
- each service's `/metrics` has the `lakta_*` series for what it served, called and ran, with the route pattern or the RPC method as the procedure, none for its health endpoint, and a trace exemplar on the api service's latency buckets;
- a service started with an unknown config key exits with an error that names the key;
- each service exits `0` on `SIGTERM`.

The test needs a Postgres on `localhost:5432` (user, password and database `test`) and downloads the Temporal dev server on first use. It creates its own database, applies the schema with the data service's `migrate` subcommand and loads `db_data.sql`. Ports, the DSN and the service targets are set through `LAKTA_MODULES__...` environment variables on top of the shared `lakta.yaml`; the OTLP exporters are set to `none` the same way, as no collector is running.

```bash
mise run test-integration   # with the other integration tests

cd examples/microservices
LAKTA_INTEGRATION=1 go test -tags integration -count=1 ./e2e/...
```

Without `LAKTA_INTEGRATION` the test is skipped. When it fails it prints the captured log of every service.
