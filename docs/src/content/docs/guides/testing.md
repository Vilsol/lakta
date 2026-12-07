---
title: Testing with testkit
description: Unit and integration testing using Harness, RuntimeHarness, and mock modules.
---

`pkg/testkit` provides test infrastructure so you can test modules without spinning up a full service.

## Application code needs no harness

Types that receive their dependencies through a constructor are tested by calling the constructor with fakes. No DI context is involved:

```go
func TestHandlers_ListOrders(t *testing.T) {
    h := NewHandlers(&fakeDataClient{})

    // call h.listOrders and assert
}
```

The rest of this page is about testing modules and the wiring between them.

## Harness — unit testing a module

`NewHarness` creates a context that carries DI, suitable for testing a single module's `Init` in isolation. A module's `Init` takes its dependencies as parameters, so a test does not call it directly: `lakta.InitModule(ctx, m)` resolves the parameters from the harness's DI and registers the results, the way the runtime does.

```go
func TestMyModule_Init(t *testing.T) {
    // Provide config if the module is Configurable
    h := testkit.NewHarness(t).WithData(map[string]any{
        "modules": map[string]any{"app": map[string]any{"mymodule": map[string]any{
            "default": map[string]any{"host": "0.0.0.0", "port": 9000},
        }}},
    })

    // Init requires a *slog.Logger; give it a double.
    testkit.WithValue(h, slog.New(slog.DiscardHandler))

    m := mymodule.NewModule()

    // The runtime calls LoadConfig before Init; with a Harness you do it yourself.
    k, err := lakta.Invoke[*koanf.Koanf](h.Ctx())
    testza.AssertNoError(t, err)
    testza.AssertNoError(t, m.LoadConfig(k))

    testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))

    // Look up what the module registered
    svc, err := lakta.Invoke[*mymodule.MyService](h.Ctx())
    testza.AssertNoError(t, err)
    testza.AssertEqual(t, "0.0.0.0:9000", svc.Address)
}
```

`mymodule` is the module from [Writing a Custom Module](/lakta/guides/custom-module/): its `Init` takes a required `*slog.Logger` and an optional `*health.Health`.

`InitModule` validates the module's config before it calls `Init`, as the runtime does: `required` and `enum` tags and `Validate()` methods are checked, and a violation is returned without running `Init`. A module that reports `Enabled() == false` is not validated. `LoadConfig` is strict as well, so a key in the test data that the config struct has no field for is an error:

```go
m := mymodule.NewModule(func(c *mymodule.Config) { c.Timeout = 0 })

err := lakta.InitModule(h.Ctx(), m)
testza.AssertNotNil(t, err)
testza.AssertContains(t, err.Error(), "timeout must be positive")
```

To set a field for a test, pass a function literal as above. Modules have no per-field options.

Register a value for every required parameter with `testkit.WithValue` before calling `InitModule`. A required parameter nothing provides makes `InitModule` return an error matching `lakta.ErrUnmetDependency`; a `lakta.Optional[T]` parameter is simply absent:

```go compile=test imports="log/slog,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/testkit"
h := testkit.NewHarness(t)
testkit.WithValue(h, slog.New(slog.DiscardHandler))

logger, err := lakta.Invoke[*slog.Logger](h.Ctx())
if err != nil {
    t.Fatal(err)
}
_ = logger
```

`WithValue` registers the value under its static type. To register it as an interface, name the type: `testkit.WithValue[v1.DataServiceClient](h, fake)`.

## RuntimeHarness — integration testing

`NewRuntimeHarness` starts a full `Runtime` in a goroutine and gives you a `Shutdown()` to stop it cleanly. It returns once the runtime is ready (every module initialized, async modules started) or boot has failed. `Shutdown` returns the runtime's error, so a wiring mistake such as a missing dependency fails the test. A harness runtime has no drain delay, so `Shutdown` stops everything at once; to test what a module does while the service drains, add `testkit.WithDrainDelay(d)` to the modules.

```go
func TestMyModule_Start(t *testing.T) {
    rh := testkit.NewRuntimeHarness(t,
        config.NewModule(config.WithConfigDirs("/nonexistent")), // skip config files
        tint.NewModule(),
        slog.NewModule(),
        mymodule.NewModule(),
    )

    // runtime is now running; test behavior
    // e.g. make an HTTP request, invoke a gRPC method

    testza.AssertNoError(t, rh.Shutdown())
}
```

To replace a dependency with a fake, provide the fake from a constructor. The modules and constructors under test receive it like any other value:

```go
rh := testkit.NewRuntimeHarness(t,
    lakta.Provide(
        func() v1.DataServiceClient { return &fakeDataClient{} },
        NewHandlers, // func NewHandlers(c v1.DataServiceClient) *Handlers
    ),
    fiberserver.NewModule(fiberserver.WithRouter(registerRoutes)),
)
```

## Slice — a subset of modules with doubles

`NewSlice` boots some modules of a service and lets `testkit.Mock` stand in for the rest. A mock satisfies a dependency like a module would, required or optional:

```go compile=test imports="log/slog,github.com/Vilsol/lakta/pkg/lakta,github.com/Vilsol/lakta/pkg/testkit"
type Greeter struct{ logger *slog.Logger }

newGreeter := func(logger *slog.Logger) *Greeter { return &Greeter{logger: logger} }

s := testkit.NewSlice(t, lakta.Provide(newGreeter))
testkit.Mock(s, slog.New(slog.DiscardHandler)) // stands in for the slog module
s.Start()

// Start returns once every module is initialized, so DI is readable.
greeter := testkit.Get[*Greeter](s)
_ = greeter

// Shutdown stops the runtime and returns its error.
if err := s.Shutdown(); err != nil {
    t.Fatal(err)
}
```

`Start` runs the runtime in the background and returns when it is ready or boot has failed. A boot failure is returned by `Shutdown`.

`Start` validates the slice before any `Init` runs and fails the test with a message naming what is missing. A slice that holds only `sql.NewModule()` reports:

```
slice incomplete: *sql.DB required by *sql.Module — add it, or Mock[*sql.DB](s, ...)
```

Mocking a type that a module in the slice also provides is reported as a collision. `Mock` registers under its static type; name the type to mock an interface: `testkit.Mock[v1.DataServiceClient](s, fake)`.

## Mock modules

Use mock modules to satisfy the runtime when you don't need real implementations:

```go compile=test imports="github.com/Vilsol/lakta/pkg/testkit"
mock := testkit.NewMockModule()           // basic Module
syncMock := testkit.NewMockSyncModule()   // SyncModule, has BlockStart chan
asyncMock := testkit.NewMockAsyncModule() // AsyncModule
_, _, _ = mock, syncMock, asyncMock
```

`MockSyncModule.BlockStart` is a `chan struct{}`, nil by default. Set it to make `Start` block until the channel is closed or the context is cancelled:

```go compile=test imports="time,github.com/Vilsol/lakta/pkg/testkit"
syncMock := testkit.NewMockSyncModule()
syncMock.BlockStart = make(chan struct{})

go func() {
    time.Sleep(100 * time.Millisecond)
    close(syncMock.BlockStart)
}()
```

## Hot-reload testing

A harness with config also provides a `config.ReloadNotifier`. `h.Notifier()` returns it so the test can fire a reload:

```go compile=test imports="github.com/knadh/koanf/v2,github.com/Vilsol/lakta/pkg/testkit"
h := testkit.NewHarness(t).WithData(map[string]any{
    "app": map[string]any{"workers": 8},
})

newK := koanf.New(".")
_ = newK.Load(testkit.MapProvider(map[string]any{"app": map[string]any{"workers": 16}}), nil)

h.Notifier().FireReload(newK) // calls every registered OnReload callback
```

## Assertions

Always use `testza`:

```go
testza.AssertNoError(t, err)
testza.AssertNotNil(t, result)
testza.AssertEqual(t, expected, actual)
```

### Errors from handlers and services

Assert on the code a caller would be told, not on the error text. `apperrors.CodeOf(err)` returns it for any error: the code of an `AppError` anywhere in the chain, `INTERNAL` for any other error, and `""` for nil. `apperrors.FromError(err)` gives the whole `*AppError` when the test also checks the reason, the metadata or the field violations.

```go compile=decl
import (
    "testing"

    "github.com/MarvinJWendt/testza"

    apperrors "github.com/Vilsol/lakta/pkg/errors"
)

// findNote stands in for the handler or service method under test.
func findNote(id string) error {
    return apperrors.NotFound("note not found").WithReason("NOTE_NOT_FOUND").WithMeta("note_id", id)
}

func TestFindNote_Missing(t *testing.T) {
    err := findNote("missing")

    testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.CodeOf(err))
    testza.AssertEqual(t, "NOTE_NOT_FOUND", apperrors.FromError(err).Reason)
}
```

`CodeOf` does not consult the [mappers](/lakta/modules/errors/#mapping-foreign-errors) a service provides. For code that relies on one, such as a repository that returns the driver's `sql.ErrNoRows`, ask the mappers: `mappers.FromError(err).Code`. To fake a failed call to another service, return `apperrors.Downstream(apperrors.CodeNotFound, nil)` from the fake client.
