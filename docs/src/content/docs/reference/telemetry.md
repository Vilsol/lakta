---
title: Telemetry
description: The metrics and spans every lakta server, client and task runner emits, their Prometheus names, and queries that work for all transports at once.
---

Every lakta module that serves requests, makes calls or runs background tasks emits the same telemetry, from `pkg/telemetry`: one set of metrics with one set of attributes, and a span per request, call or task. A dashboard or an alert written against it fits a service whatever it speaks.

The instrumentation sits in the telemetry slot of each [pipeline](/lakta/core-concepts/pipeline/). `ReplaceSlot(SlotTelemetry)` without a value turns it off for that module, and with a value puts another instrumentation in its place.

## Metrics

| Instrument | Kind | Unit | Attributes | One measurement is |
|---|---|---|---|---|
| `lakta.server.request.duration` | histogram | `s` | `lakta.transport`, `lakta.procedure`, `lakta.code`, `lakta.instance` | a request served; a stream counts once, for as long as it was open |
| `lakta.server.active_requests` | up-down counter | `{request}` | `lakta.transport`, `lakta.procedure`, `lakta.instance` | the requests being served right now |
| `lakta.client.request.duration` | histogram | `s` | `lakta.transport`, `lakta.procedure`, `lakta.code`, `lakta.instance` | a call made, with every retry inside it |
| `lakta.task.duration` | histogram | `s` | `lakta.task.kind`, `lakta.procedure`, `lakta.code`, `lakta.instance` | one run of a background task |

The three histograms share their bucket boundaries, in seconds: `0.005`, `0.01`, `0.025`, `0.05`, `0.075`, `0.1`, `0.25`, `0.5`, `0.75`, `1`, `2.5`, `5`, `7.5`, `10`.

All four are created under the instrumentation scope `github.com/Vilsol/lakta/pkg/telemetry`.

### Attributes

| Attribute | Values |
|---|---|
| `lakta.transport` | On a server `fiber`, `grpc` or `connect`. On a client `grpc`, `connect` or `http` |
| `lakta.task.kind` | `job` (scheduler), `pool` (worker pool), `event` (an asynchronous event handler), `activity` (Temporal) |
| `lakta.procedure` | What was asked for, from a bounded set: see [Procedure](#procedure) |
| `lakta.code` | `OK`, or the canonical [error code](/lakta/modules/errors/#codes): see [Code](#code) |
| `lakta.instance` | The name of the module instance (`default` unless the module was given a name), so two servers or two clients in one process are separate series |

### Procedure

`lakta.procedure` is the string the access log writes as `procedure`, with two exceptions on fiber: for a request no route serves the log has the path, and for a `HEAD` request served by a `GET` route the log keeps `HEAD`.

| Module | Procedure | Example |
|---|---|---|
| fiber server | the method and the route pattern, never the path | `GET /orders/:id` |
| gRPC server, gRPC client | the full method | `/shop.v1.Orders/Get` |
| Connect server, Connect client | the procedure | `/shop.v1.Orders/Get` |
| HTTP client | the request method, or the name the caller gave the call | `GET` |
| scheduler | the job name | `cleanup` |
| worker pool | the pool name | `mailer` |
| event bus | the event type | `orders.OrderPlaced` |
| Temporal | the activity type | `ChargeCard` |

A request that matches nothing gets one fixed name instead of what the caller sent, so a scanner cannot create series:

- fiber: `GET (unmatched)`, the method followed by ` (unmatched)`, for a path no route serves. A request that is turned away before its handler (401, 429) is still counted against the route it was heading for.
- gRPC server: `(unknown)` for a method no service declares. Only a server given `grpc.UnknownServiceHandler` sees such a call; without one grpc-go answers it before any slot runs and it is not measured, like a Connect request for a path no service is mounted at.
- HTTP client: `_OTHER` for a method that is not one of the standard nine.

A plain HTTP call has no route pattern, and its path may hold an ID, so it is measured under its method alone. `httpclient.WithProcedure` names the calls made with a context, and that name is used as the procedure and the span name:

```go compile=skip
ctx = httpclient.WithProcedure(ctx, "GET /invoices/:id")
req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/invoices/"+id, nil)
```

### Code

`lakta.code` is `OK` or one of `NOT_FOUND`, `INVALID_ARGUMENT`, `VALIDATION`, `UNAUTHENTICATED`, `PERMISSION_DENIED`, `ALREADY_EXISTS`, `FAILED_PRECONDITION`, `ABORTED`, `RESOURCE_EXHAUSTED`, `CANCELED`, `INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED` and `UNIMPLEMENTED`. It is spelled the same on every transport: a missing order is `NOT_FOUND` whether it was answered as a 404, a gRPC `NotFound` or a Connect `not_found`.

| Side | The code is |
|---|---|
| Server | what the [error boundary](/lakta/core-concepts/pipeline/#how-errors-are-rendered) told the caller. When something else wrote the answer (a middleware that sets a status, a replaced boundary) it is derived from the HTTP status or the gRPC code |
| Client | the callee's answer: its gRPC or Connect code, or its HTTP status (a 4xx without a code of its own is `INVALID_ARGUMENT`, a 5xx `INTERNAL`). A call that got no answer has the code of its failure: `UNAVAILABLE`, `DEADLINE_EXCEEDED` or `CANCELED`, or the code of the error when a slot of the client turned the call away, such as an open circuit breaker |
| Task | the code the returned error would be answered with on a server: an `AppError`'s own code, `INTERNAL` for any other error and for a panic |

Four codes are a fault of the service and not of its caller, the ones answered with an HTTP status of 500 or above: `INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED` and `UNIMPLEMENTED`. `apperrors.Code.ServerFault` reports it.

## Spans

Each measurement has a span, named after the procedure in the form the OpenTelemetry conventions use for the protocol.

| Module | Span name | Kind | Standard attributes |
|---|---|---|---|
| fiber server | `GET /orders/:id` | server | `http.request.method`, `http.route`, `url.path`, `url.scheme`, `http.response.status_code` |
| gRPC server | `shop.v1.Orders/Get` | server | `rpc.system` (`grpc`), `rpc.service`, `rpc.method`, `rpc.grpc.status_code` |
| Connect server | `shop.v1.Orders/Get` | server | `rpc.system` (`connect_rpc`), `rpc.service`, `rpc.method`, and `rpc.connect_rpc.error_code` on a failed call |
| gRPC client | `shop.v1.Orders/Get` | client | as the gRPC server, plus `server.address` and `server.port` of the configured target |
| Connect client | `shop.v1.Orders/Get` | client | as the Connect server, plus `server.address` of the configured base URL |
| HTTP client | `GET`, or the name given with `WithProcedure` | client | `http.request.method`, `server.address`, `server.port`, `url.full` without its query string, `http.response.status_code` |
| scheduler, worker pool, event bus | the kind and the name: `job cleanup` | internal | |
| Temporal activity | the Temporal SDK's own span, `RunActivity:ChargeCard` | | lakta measures an activity and leaves tracing it to the SDK's interceptor, which also traces workflows |

Every span lakta starts also carries the attributes of its metric: `lakta.transport` or `lakta.task.kind`, `lakta.procedure`, `lakta.code` and `lakta.instance`. Server spans and the task spans lakta starts carry `lakta.request_id` (`lakta.RequestIDAttribute`), set by the request ID slot, so a trace can be found from the `request_id` of a log line.

Nothing a caller chooses freely or that may hold a secret is recorded: no query string, no `Host` header, no caller address or port, no user name.

### Status

The answer decides whether a span is marked failed, not what was logged along the way.

| Span | Status `Error` when | Otherwise |
|---|---|---|
| Server | the code is a fault of the service (`INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED`, `UNIMPLEMENTED`) | unset: a `NOT_FOUND` or a failed validation is the caller's mistake and the service worked |
| Client | the call did not succeed, whatever the code | unset |
| Task | the task returned an error or panicked | unset |

A failed span has the code as its status description and the error as an `exception` event. On a server that is the error the handler returned, before it was rendered: the caller of an `INTERNAL` answer sees `internal error`, the span has the cause.

A log line never changes the status of a span, at any level. See [Logging](/lakta/modules/logging/#logs-and-traces) for what ties log lines to traces.

### Trace context

Servers continue the trace the caller sent and clients send theirs to the callee, with the propagator the [otel module](/lakta/modules/otel/) provides: W3C `traceparent`, `tracestate` and `baggage` headers by default (metadata on gRPC). A task started from a request (a pool task, an event, a workflow) continues that request's trace; a scheduled job starts a new one.

### What is left out

- **The module's own health endpoint** (fiber's `health_path`, the gRPC server's `health_check`) is neither measured nor traced, as it is not in the access log: probes arrive every few seconds. A health service the application registers itself is measured like any other.
- **Handlers mounted outside the pipeline**, such as Connect's `WithUnprotectedHandler`, run no slot and so no telemetry.
- **Request and response sizes, and per-message events on streams**, are not recorded.

## Where it is reported

Every module takes the tracer provider, the meter provider and the propagator from DI, where the [otel module](/lakta/modules/otel/) puts them, and falls back to the process-wide OpenTelemetry ones when no module provides them. A service therefore does not report part of its telemetry to one place and part to another.

Two things report to the process-wide providers only, because they run without DI: the gRPC connection of the Temporal module to the Temporal server, and pgx's `RunMigrations` and `Config.NewPoolConfig` when called directly. With an otel instance that has `global: false` they report nothing.

## Prometheus names

The [management server](/lakta/modules/management/) exposes the metrics on `/metrics` under these names.

| Instrument | Series |
|---|---|
| `lakta.server.request.duration` | `lakta_server_request_duration_seconds_bucket`, `lakta_server_request_duration_seconds_sum`, `lakta_server_request_duration_seconds_count` |
| `lakta.server.active_requests` | `lakta_server_active_requests` (a gauge) |
| `lakta.client.request.duration` | `lakta_client_request_duration_seconds_bucket`, `lakta_client_request_duration_seconds_sum`, `lakta_client_request_duration_seconds_count` |
| `lakta.task.duration` | `lakta_task_duration_seconds_bucket`, `lakta_task_duration_seconds_sum`, `lakta_task_duration_seconds_count` |

The labels are `lakta_transport`, `lakta_task_kind`, `lakta_procedure`, `lakta_code` and `lakta_instance`. Every series also has the labels `otel_scope_name`, `otel_scope_version` and `otel_scope_schema_url`. The service name and the other resource attributes are on `target_info` only; the label that names the service on each series (`job` in the queries below) is whatever the scrape configuration assigns.

Metrics pushed over OTLP keep their OpenTelemetry names; what they are called in Prometheus is then up to the collector or the receiver, which by default translate them to the names above.

### Exemplars

A latency bucket carries the trace ID of a sampled request that landed in it, so a dashboard can jump from a slow bucket to a trace of a slow request. `/metrics` serves exemplars to a scraper that asks for the OpenMetrics format, as Prometheus does; it keeps them when started with `--enable-feature=exemplar-storage`.

## Queries

These work for a fleet with mixed transports. Add `job`, or the label that names the service, to the `by` clauses to split by service.

### Requests served

```text
# Request rate by procedure
sum by (lakta_transport, lakta_procedure) (
  rate(lakta_server_request_duration_seconds_count[5m])
)

# Share of requests that failed through a fault of the service, by procedure.
# The "or" makes a procedure without faults 0 instead of absent.
(
  sum by (lakta_transport, lakta_procedure) (
    rate(lakta_server_request_duration_seconds_count{lakta_code=~"INTERNAL|UNAVAILABLE|DEADLINE_EXCEEDED|UNIMPLEMENTED"}[5m])
  )
  or
  0 * sum by (lakta_transport, lakta_procedure) (rate(lakta_server_request_duration_seconds_count[5m]))
)
/
sum by (lakta_transport, lakta_procedure) (
  rate(lakta_server_request_duration_seconds_count[5m])
)

# p99 latency by procedure
histogram_quantile(0.99, sum by (le, lakta_transport, lakta_procedure) (
  rate(lakta_server_request_duration_seconds_bucket[5m])
))

# Requests in flight
sum by (lakta_transport, lakta_procedure) (lakta_server_active_requests)
```

### Outbound calls

`lakta_instance` is the client module's instance name, which names the callee when each client is named after what it calls.

```text
# Call rate by callee and procedure
sum by (lakta_instance, lakta_procedure) (
  rate(lakta_client_request_duration_seconds_count[5m])
)

# Share of calls that failed, by callee and procedure
(
  sum by (lakta_instance, lakta_procedure) (
    rate(lakta_client_request_duration_seconds_count{lakta_code!="OK"}[5m])
  )
  or
  0 * sum by (lakta_instance, lakta_procedure) (rate(lakta_client_request_duration_seconds_count[5m]))
)
/
sum by (lakta_instance, lakta_procedure) (
  rate(lakta_client_request_duration_seconds_count[5m])
)

# p99 latency by callee and procedure, retries included
histogram_quantile(0.99, sum by (le, lakta_instance, lakta_procedure) (
  rate(lakta_client_request_duration_seconds_bucket[5m])
))
```

To count only the callee's own faults, select `lakta_code=~"INTERNAL|UNAVAILABLE|DEADLINE_EXCEEDED|UNIMPLEMENTED"` as for servers.

### Background tasks

```text
# Runs per second by kind and task
sum by (lakta_task_kind, lakta_procedure) (
  rate(lakta_task_duration_seconds_count[5m])
)

# Share of runs that failed
(
  sum by (lakta_task_kind, lakta_procedure) (
    rate(lakta_task_duration_seconds_count{lakta_code!="OK"}[5m])
  )
  or
  0 * sum by (lakta_task_kind, lakta_procedure) (rate(lakta_task_duration_seconds_count[5m]))
)
/
sum by (lakta_task_kind, lakta_procedure) (
  rate(lakta_task_duration_seconds_count[5m])
)

# p99 run time
histogram_quantile(0.99, sum by (le, lakta_task_kind, lakta_procedure) (
  rate(lakta_task_duration_seconds_bucket[5m])
))
```

A job that runs once an hour produces no rate over five minutes: for rare tasks use `increase(...[1d])` in place of `rate(...[5m])`.

## Other instruments

The modules below have instruments of their own. Their names predate the contract above and are not uniform, so both names are listed: the one in the code and the one a dashboard queries.

| Module | Instrument | Kind | Prometheus name | Attributes (as labels) |
|---|---|---|---|---|
| [cache](/lakta/modules/cache/) | `cache_hits_total` | counter | `cache_hits_total` | `cache`, `lakta_instance` |
| | `cache_misses_total` | counter | `cache_misses_total` | `cache`, `lakta_instance` |
| | `cache_evictions_total` | counter | `cache_evictions_total` | `cache`, `lakta_instance` |
| | `cache_size` | gauge | `cache_size` | `cache`, `lakta_instance` |
| [resilience](/lakta/modules/resilience/) | `resilience.shed.total` | counter | `resilience_shed_total` | `policy`, `primitive`, `lakta_instance` |
| | `resilience.hedge.total` | counter | `resilience_hedge_total` | `policy`, `lakta_instance` |
| | `resilience.limit` | gauge | `resilience_limit` | `policy`, `lakta_instance` |
| | `resilience.inflight` | gauge | `resilience_inflight` | `policy`, `lakta_instance` |
| [database](/lakta/modules/database/) | `db.client.query.duration` | histogram, `s` | `db_client_query_duration_seconds` | `db_query_name`, `db_namespace`, `error_type` (failed statements), `lakta_instance` |
| | `db.client.operation.duration` (otelpgx) | histogram, `s` | `db_client_operation_duration_seconds` | `db_system_name`, `pgx_operation_type`, `lakta_instance` |
| | `db.client.operation.errors` (otelpgx) | counter | `db_client_operation_errors_total` | `db_system_name`, `pgx_operation_type`, `lakta_instance` |
| [Temporal](/lakta/modules/temporal/) | `temporal_dial_failures` | counter | `temporal_dial_failures_total` | `lakta_instance` |
| | `temporal_worker_connected` | gauge | `temporal_worker_connected` | `lakta_instance` |
| | `rpc.client.call.duration` (otelgrpc, the connection to the Temporal server) | histogram, `s` | `rpc_client_call_duration_seconds` | `rpc_method`, `rpc_system_name`, `rpc_response_status_code`, `server_address`, `server_port` |
| [otel](/lakta/modules/otel/), Go runtime | `go.memory.used` | gauge, `By` | `go_memory_used_bytes` | `go_memory_type` |
| | `go.memory.limit` | gauge, `By` | `go_memory_limit_bytes` | |
| | `go.memory.allocated` | counter, `By` | `go_memory_allocated_bytes_total` | |
| | `go.memory.allocations` | counter | `go_memory_allocations_total` | |
| | `go.memory.gc.goal` | gauge, `By` | `go_memory_gc_goal_bytes` | |
| | `go.goroutine.count` | gauge | `go_goroutine_count` | |
| | `go.processor.limit` | gauge | `go_processor_limit` | |
| | `go.config.gogc` | gauge, `%` | `go_config_gogc_percent` | |

The cache metrics exist for caches with `record_stats` only. The resilience gauges exist for policies with an adaptive limiter. `go.memory.limit` is reported only when a memory limit is set (`GOMEMLIMIT`).

The two database histograms share their boundaries, in seconds: `0.001`, `0.0025`, `0.005`, `0.01`, `0.025`, `0.05`, `0.1`, `0.25`, `0.5`, `1`, `2.5`, `5`, `10`. The pgx module sets them on `db.client.query.duration`; otelpgx sets none on `db.client.operation.duration`, so the otel module gives it the same ones through a view.

`rpc.client.call.duration` holds every call the Temporal SDK makes to the Temporal server, the workers' long polls included, and none of the service's own gRPC client calls, which are in `lakta.client.request.duration`.
