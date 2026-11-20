package slog

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestLevelControllerSetLevelLetsDebugPass(t *testing.T) {
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t)
	h = testkit.WithValue[slog.Handler](h, upstream)

	m := NewModule()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])

	rec := slog.NewRecord(time.Now(), slog.LevelDebug, "before", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec))
	testza.AssertEqual(t, 0, len(upstream.records))

	m.SetLevel(slog.LevelDebug)
	testza.AssertEqual(t, slog.LevelDebug, m.Level())

	rec2 := slog.NewRecord(time.Now(), slog.LevelDebug, "after", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec2))
	testza.AssertEqual(t, 1, len(upstream.records))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestLevelControllerPreservesPerPackageRules(t *testing.T) {
	upstream := &recordingHandler{}
	h := testkit.NewHarness(t)
	h = testkit.WithValue[slog.Handler](h, upstream)

	pkg := laktaModule + "/pkg/logging/slog"
	m := NewModule(func(c *Config) {
		c.Level = levelError
		c.Levels = map[string]string{pkg: levelDebug}
	})
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	// Change the default level; the per-package debug override must survive.
	m.SetLevel(slog.LevelWarn)
	testza.AssertEqual(t, slog.LevelWarn, m.Level())

	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	rec := slog.NewRecord(time.Now(), slog.LevelDebug, "pkg debug", pcs[0])
	testza.AssertNil(t, m.filter.Handle(context.Background(), rec))
	testza.AssertEqual(t, 1, len(upstream.records))
}
