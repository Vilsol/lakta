package telemetry_test

import (
	"context"
	"testing"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

func benchProviders() map[string]telemetry.Providers {
	propagator := propagation.TraceContext{}

	return map[string]telemetry.Providers{
		"noop": {Tracer: nooptrace.NewTracerProvider(), Meter: noop.NewMeterProvider(), Propagator: propagator},
		"sdk-unsampled": {
			Tracer:     sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())),
			Meter:      sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())),
			Propagator: propagator,
		},
		"sdk-sampled": {
			Tracer:     sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample())),
			Meter:      sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())),
			Propagator: propagator,
		},
	}
}

func BenchmarkServer(b *testing.B) {
	for name, providers := range benchProviders() {
		server, err := telemetry.NewServer(providers, transportFb, instance)
		if err != nil {
			b.Fatal(err)
		}

		headers := propagation.MapCarrier{}

		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				_, call := server.Start(context.Background(), getOrder, getOrder, headers)
				call.End("", nil)
			}
		})
	}
}

func BenchmarkTask(b *testing.B) {
	task := lakta.Task{Kind: lakta.TaskJob, Name: cleanupJob, Instance: instance}
	run := func(context.Context) error { return nil }

	for name, providers := range benchProviders() {
		mw, err := telemetry.Task(providers)
		if err != nil {
			b.Fatal(err)
		}

		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				_ = mw(context.Background(), task, run)
			}
		})
	}
}
