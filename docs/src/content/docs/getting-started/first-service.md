---
title: Your First Service
description: Build a minimal working Lakta service from scratch.
---

This guide walks you through building a minimal HTTP service with structured logging.

## main.go

```go
package main

import (
    "os"

    "github.com/Vilsol/lakta/pkg/config"
    fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
    "github.com/Vilsol/lakta/pkg/lakta"
    "github.com/Vilsol/lakta/pkg/logging/slog"
    "github.com/Vilsol/lakta/pkg/logging/tint"
    "github.com/gofiber/fiber/v3"
)

func main() {
    runtime := lakta.NewRuntime(
        config.NewModule(
            config.WithConfigDirs(".", "./config"),
            config.WithArgs(os.Args[1:]),
        ),
        tint.NewModule(),
        slog.NewModule(),
        lakta.Provide(NewMyService),
        fiberserver.NewModule(
            fiberserver.WithRouter(registerRoutes),
        ),
    )

    if err := runtime.Run(); err != nil {
        os.Exit(1)
    }
}
```

## Providing a service

A service is a plain type with a constructor:

```go compile=decl
type MyService struct{}

func NewMyService() *MyService { return &MyService{} }

func (s *MyService) Greet() string { return "hello" }
```

`lakta.Provide(NewMyService)` calls the constructor once at startup and registers the `*MyService` it returns. If the constructor had parameters, the runtime would fill them from what other modules and constructors provide — see [Dependency Injection](/lakta/core-concepts/dependency-injection/).

## Registering routes

Routes are registered via `WithRouter`. The router receives the fully initialized `*fiber.App`; any further parameters are resolved from DI, so it can take the service directly:

```go compile=decl imports="github.com/gofiber/fiber/v3"
type MyService struct{}

func (s *MyService) Greet() string { return "hello" }

func registerRoutes(app *fiber.App, svc *MyService) {
    app.Get("/hello", func(c fiber.Ctx) error {
        return c.JSON(fiber.Map{"message": svc.Greet()})
    })
}
```

The service is resolved once, when the router runs during startup. If nothing provides `*MyService`, the runtime refuses to start and names the missing type.

The position of `lakta.Provide` in the `NewRuntime` call does not matter: the runtime works out from the router's parameters that the fiber module must initialize after it.

## lakta.yaml

The config module looks for a file named `lakta` (`lakta.yaml`, `lakta.yml`, `lakta.json` or `lakta.toml`) in the directories passed to `WithConfigDirs`:

```yaml
modules:
  http:
    fiber:
      default:
        host: "0.0.0.0"
        port: 8080
```

## Running

```bash
go run ./main.go
```
