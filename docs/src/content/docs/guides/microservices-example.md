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
    pgx.NewModule(pgx.WithName("main"), pgx.WithMigrations(migrationsFS)),
    sql.NewModule(),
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
    // ...
}
```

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
    _, err := a.data.UpdateOrderStatus(ctx, &v1.UpdateOrderStatusRequest{
        OrderId:   orderID,
        NewStatus: orderStatus,
    })
    return err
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
    // ...
}
```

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
    resp, err := h.data.CreateOrder(c.Context(), &v1.CreateOrderRequest{...})
    if err != nil {
        return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": err.Error()})
    }

    if _, err := h.workflow.StartOrderWorkflow(c.Context(), &v1.StartOrderWorkflowRequest{
        OrderId: resp.GetOrder().GetId(),
    }); err != nil {
        return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": err.Error()})
    }

    return c.JSON(fiber.Map{"order": resp.GetOrder()})
}
```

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
