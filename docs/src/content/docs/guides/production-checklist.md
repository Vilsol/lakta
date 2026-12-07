---
title: Production Checklist
description: What to verify before a Lakta service takes production traffic.
---

A pass over every switch worth flipping before a Lakta service takes real traffic. Each item links to the page that covers it in depth.

## Configuration

- [ ] **Secrets come from the environment**, not config files — every key has a `LAKTA_...` form ([reference](/lakta/reference/env-vars/))
- [ ] **Config files validate in CI/IDE** against the [published JSON schema](/lakta/reference/config-schema/) — the service itself refuses to start on an unknown key, a missing required value or a value outside its allowed set, so catch those before the rollout does ([configuration](/lakta/core-concepts/configuration/#checks-at-startup))
- [ ] **`config.WithStrict()` is on when the service has its own config file** — a mistyped category, type or instance name is then a startup error instead of a warning; leave it off when several services share one file ([configuration](/lakta/core-concepts/configuration/#sections-no-module-reads))
- [ ] **Per-environment values are in configuration, not code** — a field set in a `NewModule` option is only a default that config files, env vars and flags override ([configuration](/lakta/core-concepts/configuration/#sources-lowest--highest-priority))
- [ ] **Hot-reload behavior is intentional** — a changed config file is applied live only for the keys marked reloadable (log levels, verifier issuers, caches, feature flags, scheduler jobs); a change to any other key logs a warning and waits for a restart. Make sure that's what you want for each, and watch the reload log lines after editing a mounted config ([configuration](/lakta/core-concepts/configuration/#reloadable-settings))

## Traffic

- [ ] **HTTP timeouts and body limit fit your traffic** — the Fiber module defaults to 30s read, 60s write and 120s idle timeouts and a 4 MiB body limit; adjust `read_timeout`, `write_timeout`, `idle_timeout` and `body_limit` in config ([HTTP module](/lakta/modules/http/#server-settings))
- [ ] **gRPC keepalive matches your clients** — the server's `keepalive.min_time` must not exceed the clients' ping interval ([gRPC server](/lakta/modules/grpc-server/#keepalive))
- [ ] **Public servers shed load** — a rate limit or bulkhead policy in `SlotLimits` (and, on gRPC, a tap handle) rejects overload before auth and handlers run ([resilience](/lakta/modules/resilience/#limiting-a-server))
- [ ] **Readiness gates on real dependencies** — register a health check per hard dependency (database ping, downstream API) so the pod leaves rotation when they fail ([health](/lakta/modules/health/))

## Observability

- [ ] **OpenTelemetry exports somewhere** — set the otel `endpoint` and `service_name`; traces, metrics, and logs are wired through automatically ([otel module](/lakta/modules/otel/))
- [ ] **`service_name` is the service's own** — left at the default every service reports as `lakta` and a startup warning says so ([otel module](/lakta/modules/otel/#service-name))
- [ ] **Dashboards and alerts use the `lakta_*` series** — request rate, fault ratio and latency are the same query for every transport, for outbound calls and for background tasks ([telemetry](/lakta/reference/telemetry/#queries))
- [ ] **Alerts on servers select the service's own faults** (`lakta_code` of `INTERNAL`, `UNAVAILABLE`, `DEADLINE_EXCEEDED`, `UNIMPLEMENTED`), not every answer that is not `OK`: a `NOT_FOUND` is the caller's mistake ([telemetry](/lakta/reference/telemetry/#code))
- [ ] **Log level is `info` or higher** and structured logging goes through `slox` with context, so every line written under a request or a task carries its `trace_id`, `span_id` and `request_id` ([logging](/lakta/modules/logging/#logs-and-traces), [context-aware logging](/lakta/guides/context-logging/))

## Lifecycle

- [ ] **`terminationGracePeriodSeconds` exceeds the drain delay plus 30s** — after `SIGTERM` the runtime reports not ready and keeps serving for `drain_delay` (default `5s`), then has its 30-second shutdown deadline; `40` fits the defaults, and no `preStop` sleep is needed ([deployment](/lakta/guides/deployment/#graceful-shutdown))
- [ ] **The drain delay outlasts your load balancer** — a pod under replacement loses no request as long as traffic stops arriving within `drain_delay` of the signal: requests keep being served during the delay and those in flight at its end are completed. The default covers Kubernetes endpoint propagation; behind a load balancer that relies on its own health checks, set `modules.config.config.default.drain_delay` above check interval times unhealthy threshold. The profile must not be `dev` or `test` in production, where the default is `0` ([deployment](/lakta/guides/deployment/#the-drain-delay))
- [ ] **Liveness and readiness probes hit different endpoints** — liveness on the management server's `/health`, which never changes; readiness on `/ready`, the fiber `health_path` or the gRPC health service, which turn not-ready during the drain ([deployment](/lakta/guides/deployment/#kubernetes-probes))
- [ ] **Long-running work respects context cancellation** — `Start` blocks until ctx cancels; goroutines spawned in `StartAsync` must exit on cancel ([lifecycle](/lakta/getting-started/lifecycle/))
- [ ] **Init order is declared, not assumed** — modules that need each other say so in their `Init` signature (parameters and results) rather than relying on argument order ([modules](/lakta/core-concepts/modules/))
- [ ] **All lakta modules are at one version** — they are released and tested together. A startup log line `lakta modules are at different versions` names the ones a partial upgrade left behind; bump every `github.com/Vilsol/lakta/...` requirement together.

## Attack surface

- [ ] **Debug/actuator endpoints are disabled, authed, or absent** — pprof and config dumps do not belong on the public internet
- [ ] **Every server module requires its auth slot** — `WithRequiredSlots(SlotAuth)` on each fiber, gRPC and Connect module (plus `SlotAuthz` where an authorizer is used) makes startup fail when the slot ends up empty, instead of serving unauthenticated ([request pipeline](/lakta/core-concepts/pipeline/#required-slots))
- [ ] **Public procedures are an explicit list** — the auth slot denies by default; review what `WithPublic`, or `authz.Public()` in a rule table, lets through on each transport rather than opting individual routes in ([auth](/lakta/modules/auth/#public-procedures))
- [ ] **Every procedure has an authorization rule** — with `WithAuthorizer` and an `authz.Rules` table, startup fails while the server serves a procedure no rule covers; review which procedures the table leaves at `authz.Authenticated()` ([authorization](/lakta/modules/auth/#every-procedure-needs-a-rule))
- [ ] **Nothing is mounted outside the pipeline by accident** — on Connect, required slots refuse a plain `WithHandler`; anything meant to be outside is declared with `WithUnprotectedHandler` ([Connect](/lakta/modules/connect/#required-slots))

## Last

- [ ] **Replace a pod under load once** and confirm your own platform's numbers — that a draining service loses no routed request is tested by the framework (`examples/microservices/e2e`), given that traffic stops within the drain delay; what remains to check is that your load balancer does stop in that time and that no handler of yours runs longer than the 30-second deadline
- [ ] **Run the service with `-race` in CI** — the framework's own gates do; yours should too
