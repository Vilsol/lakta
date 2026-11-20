package slog

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestFormatJSON_OnbKeysServiceVersionAndTrace(t *testing.T) {
	var buf bytes.Buffer
	h := testkit.NewHarness(t)
	m := NewModule(
		func(c *Config) {
			c.Format = FormatJSON
			c.Service = "tmplsvc"
			c.Version = "1.2.3"
		},
		WithWriter(&buf),
	)
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(t.Context(), "op")
	defer span.End()
	sc := span.SpanContext()
	m.logger.InfoContext(ctx, "hello", "k", "v")

	var line map[string]any
	testza.AssertNil(t, json.Unmarshal(buf.Bytes(), &line))
	testza.AssertEqual(t, "hello", line["message"])
	testza.AssertEqual(t, "INFO", line["level"])
	testza.AssertEqual(t, "tmplsvc", line["service"])
	testza.AssertEqual(t, "1.2.3", line["version"])
	testza.AssertEqual(t, sc.TraceID().String(), line["trace_id"])
	testza.AssertNotNil(t, line["time"])
	_, hasMsg := line["msg"]
	testza.AssertFalse(t, hasMsg)
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestFormatText_UsesTint(t *testing.T) {
	var buf bytes.Buffer
	h := testkit.NewHarness(t)
	m := NewModule(func(c *Config) { c.Format = FormatText }, WithWriter(&buf))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	m.logger.Info("hello")
	testza.AssertTrue(t, strings.Contains(buf.String(), "INF"))
	testza.AssertFalse(t, strings.HasPrefix(buf.String(), "{"))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestFormatUnset_RequiresHandlerInDI(t *testing.T) {
	h := testkit.NewHarness(t)
	m := NewModule()
	testza.AssertNotNil(t, lakta.InitModule(h.Ctx(), m))
}

//nolint:paralleltest // Module.Init mutates the global slog default; serial by design
func TestSlogModule_TwoInstancesInOneRuntime(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var loggers lakta.Instances[*slog.Logger]

	probe := lakta.Provide(func(instances lakta.Instances[*slog.Logger], _ lakta.Instances[LevelController]) *struct{} {
		loggers = instances
		cancel()
		return &struct{}{}
	})

	var app, audit bytes.Buffer

	err := lakta.NewRuntime(
		NewModule(WithName("app"), func(c *Config) { c.Format = FormatJSON }, WithWriter(&app)),
		NewModule(
			WithName("audit"),
			func(c *Config) {
				c.Format = FormatJSON
				c.Global = false
			},
			WithWriter(&audit),
		),
		probe,
	).RunContext(ctx)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"app", "audit"}, loggers.Names())

	logger, err := loggers.Get("audit")
	testza.AssertNil(t, err)

	app.Reset()
	audit.Reset()
	logger.Info("recorded")
	testza.AssertTrue(t, strings.Contains(audit.String(), "recorded"))
	testza.AssertEqual(t, 0, app.Len())
}
