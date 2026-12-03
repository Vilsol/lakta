package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

const benchJob = "report"

var errBenchJob = errors.New("report failed")

// benchRun returns one run of a job as gocron would call it, through the
// pipeline of a module built with options. A nil provider is a service without
// the otel module, where the telemetry slot stays empty.
func benchRun(b *testing.B, provider oteltrace.TracerProvider, fn func(context.Context) error, options ...Option) func(context.Context) {
	b.Helper()

	ctx := lakta.NewContext(context.Background())
	if provider != nil {
		lakta.ProvideValue(ctx, provider)
	}

	m := NewModule(options...)
	testza.AssertNoError(b, lakta.InitModule(ctx, m))
	b.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	return m.sched.wrap(benchJob, 0, fn)
}

// BenchmarkJobRun is one run of a scheduled job: the handler alone, the
// module's pipeline without and with a tracer provider, and the pipeline with
// a default slot emptied at a time. The logger writes nowhere but still
// formats, since the scheduler logs every finished run.
func BenchmarkJobRun(b *testing.B) {
	succeed := func(context.Context) error { return nil }
	fail := func(context.Context) error { return errBenchJob }
	noop := nooptrace.NewTracerProvider()

	variants := []struct { //nolint:prealloc // a benchmark table, built once
		name     string
		provider oteltrace.TracerProvider
		fn       func(context.Context) error
		options  []Option
	}{
		{"defaults-no-otel", nil, succeed, nil},
		{"defaults", noop, succeed, nil},
		{"defaults-otel-unsampled", sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())), succeed, nil},
		{"defaults-fail", noop, fail, nil},
	}
	for _, slot := range []lakta.Slot{lakta.SlotTelemetry, lakta.SlotRequestID, lakta.SlotAccessLog, lakta.SlotErrorBoundary, lakta.SlotRecovery} {
		variants = append(variants, struct {
			name     string
			provider oteltrace.TracerProvider
			fn       func(context.Context) error
			options  []Option
		}{"no-" + slot.String(), noop, succeed, []Option{ReplaceSlot(slot)}})
	}

	// A real handler: slog.DiscardHandler would skip the formatting being measured.
	formatting := slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // see above
	ctx := slox.Into(context.Background(), formatting)

	b.Run("bare", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = succeed(ctx)
		}
	})

	for _, variant := range variants {
		b.Run(variant.name, func(b *testing.B) {
			run := benchRun(b, variant.provider, variant.fn, variant.options...)

			b.ReportAllocs()
			for b.Loop() {
				run(ctx)
			}
		})
	}
}
