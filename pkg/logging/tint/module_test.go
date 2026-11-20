package tint_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/logging/tint"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestTintModule_ProvidesHandler(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t).WithData(map[string]any{})
	m := tint.NewModule()

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	handler, err := lakta.Invoke[slog.Handler](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, handler)
}

func TestTintModule_InitWithWriter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	h := testkit.NewHarness(t)
	m := tint.NewModule(tint.WithWriter(&buf))

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	handler, err := lakta.Invoke[slog.Handler](h.Ctx())
	testza.AssertNil(t, err)

	record := slog.NewRecord(time.Now(), slog.LevelInfo, "hello", 0)
	testza.AssertNil(t, handler.Handle(context.Background(), record))
	testza.AssertTrue(t, buf.Len() > 0)
}

func TestTintModule_ConfigPathDefault(t *testing.T) {
	t.Parallel()

	m := tint.NewModule()
	testza.AssertEqual(t, "modules.logging.tint.default", m.ConfigPath())
}

func TestTintModule_ConfigPathNamed(t *testing.T) {
	t.Parallel()

	m := tint.NewModule(tint.WithName("custom"))
	testza.AssertEqual(t, "modules.logging.tint.custom", m.ConfigPath())
}

func TestTintModule_ShutdownNoop(t *testing.T) {
	t.Parallel()

	m := tint.NewModule()
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

func TestTintModule_NoKoanfSucceeds(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t) // no koanf in DI
	m := tint.NewModule()

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
}

func TestTintModule_Name_Default(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", tint.NewModule().Name())
}

func TestTintModule_Name_Custom(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "custom", tint.NewModule(tint.WithName("custom")).Name())
}

func TestTintModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var handlers lakta.Instances[slog.Handler]

	probe := lakta.Provide(func(instances lakta.Instances[slog.Handler]) *struct{} {
		handlers = instances
		cancel()
		return &struct{}{}
	})

	var console, audit bytes.Buffer

	err := lakta.NewRuntime(
		tint.NewModule(tint.WithName("console"), tint.WithWriter(&console)),
		tint.NewModule(tint.WithName("audit"), tint.WithWriter(&audit)),
		probe,
	).RunContext(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"audit", "console"}, handlers.Names())

	handler, err := handlers.Get("audit")
	testza.AssertNil(t, err)
	testza.AssertNil(t, handler.Handle(context.Background(), slog.NewRecord(time.Now(), slog.LevelInfo, "hello", 0)))
	testza.AssertTrue(t, audit.Len() > 0)
	testza.AssertEqual(t, 0, console.Len())
}
