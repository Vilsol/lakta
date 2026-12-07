package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/slox"
	noopmetric "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

const benchJob = "report"

var errBenchJob = errors.New("report failed")

// benchRun returns one run of a job as gocron would call it, through the
// pipeline of a module built with options. Empty providers are a service
// without the otel module, whose telemetry goes to the process-wide providers.
func benchRun(b *testing.B, providers telemetry.Providers, fn func(context.Context) error, options ...Option) func(context.Context) {
	b.Helper()

	ctx := lakta.NewContext(context.Background())
	if providers.Tracer != nil {
		lakta.ProvideValue(ctx, providers.Tracer)
		lakta.ProvideValue(ctx, providers.Meter)
	}

	m := NewModule(options...)
	testza.AssertNoError(b, lakta.InitModule(ctx, m))
	b.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	return m.sched.wrap(benchJob, 0, fn)
}

// BenchmarkJobRun is one run of a scheduled job: the handler alone, the
// module's pipeline without the otel module, with it disabled (no-op
// providers) and with it collecting (the SDK, the trace unsampled or
// sampled), and the pipeline with a default slot emptied at a time. The
// logger writes nowhere but still formats, since the scheduler logs every
// finished run.
func BenchmarkJobRun(b *testing.B) {
	succeed := func(context.Context) error { return nil }
	fail := func(context.Context) error { return errBenchJob }
	noop := telemetry.Providers{Tracer: nooptrace.NewTracerProvider(), Meter: noopmetric.NewMeterProvider()}
	sdk := func(sampler sdktrace.Sampler) telemetry.Providers {
		return telemetry.Providers{
			Tracer: sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler)),
			Meter:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())),
		}
	}

	type variant struct {
		name      string
		providers telemetry.Providers
		fn        func(context.Context) error
		options   []Option
	}

	variants := []variant{ //nolint:prealloc // a benchmark table, built once
		{"defaults-no-otel", telemetry.Providers{}, succeed, nil},
		{"defaults", noop, succeed, nil},
		{"defaults-otel-unsampled", sdk(sdktrace.NeverSample()), succeed, nil},
		{"defaults-otel-sampled", sdk(sdktrace.AlwaysSample()), succeed, nil},
		{"defaults-fail", noop, fail, nil},
	}
	for _, slot := range []lakta.Slot{lakta.SlotTelemetry, lakta.SlotRequestID, lakta.SlotAccessLog, lakta.SlotErrorBoundary, lakta.SlotRecovery} {
		variants = append(variants, variant{"no-" + slot.String(), noop, succeed, []Option{ReplaceSlot(slot)}})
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
			run := benchRun(b, variant.providers, variant.fn, variant.options...)

			b.ReportAllocs()
			for b.Loop() {
				run(ctx)
			}
		})
	}
}
