---
title: Deploying to Production
description: Containerize a Lakta service and wire it into Kubernetes with health probes, graceful shutdown, and environment-based config.
---

Lakta services are single static binaries with built-in health endpoints, SIGTERM handling, and environment-variable config overrides — everything a container platform expects.

## Docker image

A standard multi-stage build produces a minimal image:

```dockerfile title="Dockerfile"
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /service .

FROM gcr.io/distroless/static-debian12
COPY --from=build /service /service
COPY config/ /config/
ENTRYPOINT ["/service"]
```

Point the config module at the baked-in directory (and the working directory for local runs):

```go compile=skip
config.NewModule(
    config.WithConfigDirs(".", "/config"),
    config.WithArgs(os.Args[1:]),
),
```

## Kubernetes probes

With the `health` and `management` modules registered, the [management server](/lakta/modules/management/) answers liveness on `GET /health` and readiness on `GET /ready`, on its own port (`8081` by default). Wire them to the corresponding probes:

```yaml title="deployment.yaml"
containers:
  - name: service
    image: registry.example.com/service:latest
    ports:
      - containerPort: 8080
      - containerPort: 8081
    livenessProbe:
      httpGet: { path: /health, port: 8081 }
      periodSeconds: 10
    readinessProbe:
      httpGet: { path: /ready, port: 8081 }
      periodSeconds: 5
```

Readiness is also available on the service port: the fiber module's `health_path` and the gRPC server's `health_check` answer from the same checks. Do not point a liveness probe at them. They turn not-ready when a dependency is down and while the service [drains](#graceful-shutdown), and neither is a reason to restart the pod.

`Runtime.Ready()` is a different, in-process signal: its channel closes once every module is initialized, before the servers listen, and it runs no health checks. Probes use the endpoints above.

Register a check for every hard dependency so readiness reflects reality — a service that can't reach its database should not receive traffic:

```go compile=skip
// Add to the runtime with lakta.Provide(registerChecks).
func registerChecks(h *health.Health, pool *pgxpool.Pool) error {
    return h.Register(health.Config{
        Name:  "database",
        Check: func(ctx context.Context) error { return pool.Ping(ctx) },
    })
}
```

## Graceful shutdown

A pod that is being replaced is taken out of its Service's endpoints at about the moment it receives `SIGTERM`, not before, and proxies and load balancers apply that change a little later. A server that closed its listener on the signal would refuse the requests still routed to it in between. So on `SIGTERM` or `SIGINT` the runtime drains first:

1. **Not ready, at once.** Every readiness answer changes: the management server's `/ready` and the fiber `health_path` route answer `503` and name the reason (`"failures":{"lifecycle":"draining: the service is shutting down"}`), and the gRPC health service answers `NOT_SERVING`. Liveness (`/health` on the management server) stays `200`. One log line reports the signal and the delay.
2. **Keep serving for the drain delay.** For `drain_delay`, `5s` by default, nothing else changes: every server accepts and answers requests, and scheduled jobs, worker pools and Temporal workers keep taking work.
3. **Stop.** The context every `Start` runs under is cancelled. A module that takes work under it, such as a Temporal worker, stops polling and finishes what it is running.
4. **Shut down in reverse init order.** A server closes its listener and waits for the requests in flight. Their contexts are not cancelled, and the modules they depend on (clients, database pools) are shut down after the server, so they complete normally. The scheduler and the worker pools stop here as well, waiting for running jobs and tasks.

Steps 3 and 4 share a **30-second deadline** that starts when the drain delay ends. What has not finished by then is abandoned; on the gRPC server the contexts of the calls still running are cancelled at that point.

A second `SIGTERM` or `SIGINT` during the drain delay skips the rest of it, which is what pressing Ctrl-C twice does.

The example services' end-to-end test (`examples/microservices/e2e`) holds the framework to this: it stops a service under load behind a prober that behaves like a load balancer and requires that no routed request fails, including one still running when the listener closes.

### The drain delay

The delay is one setting for the whole service, in the config module's own section:

```yaml
modules:
  config:
    config:
      default:
        drain_delay: 5s
```

or `LAKTA_MODULES__CONFIG__CONFIG__DEFAULT__DRAIN_DELAY=5s`, or `config.WithDrainDelay` in code (configuration overrides it). Under the `dev` and `test` profiles the default is `0`: a local restart and a test have no load balancer to wait for. A value you set applies under every profile, and `0` turns the delay off.

`5s` covers endpoint propagation in a typical cluster. Behind a load balancer that learns about a backend only from its own health checks, the delay must be longer than the time those take to fail: the check interval times the unhealthy threshold.

### Kubernetes

Give the pod more time than the drain delay and the shutdown deadline together, so that the runtime, not the kubelet, ends the shutdown:

```yaml
spec:
  terminationGracePeriodSeconds: 40 # drain_delay (5s) + shutdown deadline (30s) + margin
```

No `preStop` sleep is needed. Its usual purpose is to hold `SIGTERM` back until the endpoints have been updated; the drain delay is that wait, inside the process, and unlike a sleep it also fails the readiness probe. A `preStop` sleep on top only adds its duration to every rollout.

No signal-handling code is needed in your service; the runtime owns it. Code of your own that should stop taking work as soon as the service drains, ahead of step 3, takes `*lakta.Lifecycle` as a constructor parameter and watches `DrainStarted()`.

## Configuration via environment

Every config key can be overridden with a `LAKTA_`-prefixed environment variable (double underscore separates path segments). This is the natural place for per-environment values and secrets:

```yaml
env:
  - name: LAKTA_MODULES__DB__PGX__DEFAULT__DSN
    valueFrom:
      secretKeyRef: { name: service-secrets, key: database-dsn }
  - name: LAKTA_MODULES__LOGGING__SLOG__DEFAULT__LEVEL
    value: info
```

The full key-to-variable mapping is generated in the [Environment Variables reference](/lakta/reference/env-vars/).

Environment variables are checked like any other source. A variable under a module's block that names no key of that module (`..._DEFAULT__PROT` for `port`) stops the service with an unknown-key error, as does a value outside a key's allowed set. A rollout with such a mistake fails at startup, before the pod becomes ready. See [Configuration](/lakta/core-concepts/configuration/#checks-at-startup).

If the image bakes in one config file shared by several services, each service logs a warning for the blocks it does not read. Leave `config.WithStrict()` off in that setup; turn it on when the service has a config file of its own.

## OpenTelemetry export

The `otel` module reads standard exporter settings from its config block; in a cluster you typically point it at a local collector:

```yaml
env:
  - name: LAKTA_MODULES__OTEL__OTEL__DEFAULT__ENDPOINT
    value: otel-collector.observability:4317
```

## Debug endpoints

If you register the `actuator` module, its `/debug` endpoints (pprof, goroutines, config) are powerful — and sensitive. In production either disable the sensitive groups, require auth, or don't register the module at all. See the [production checklist](/lakta/guides/production-checklist/).
