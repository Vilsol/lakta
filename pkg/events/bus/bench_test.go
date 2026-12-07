package bus_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/events/bus"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
)

const (
	benchBare     = "bare-channel"
	benchDefaults = "defaults"
	benchWithout  = "no-"
	benchKnownID  = "0192b7a4-7c1e-7d0a-9a5e-3f1c2b4d5e6f"

	benchInRequest = "in-request"
	benchNoRequest = "no-request"
)

type benchContext struct {
	name string
	ctx  context.Context //nolint:containedctx // one context per benchmark case
}

// benchContexts are the two publishers a bus sees: a request, whose ID the
// delivery keeps, and code nothing started, whose delivery gets a new one. The
// logger writes nowhere but still formats; with slog.DiscardHandler deriving
// the delivery's logger would cost nothing.
func benchContexts() []benchContext {
	// A real handler: slog.DiscardHandler would skip the formatting being measured.
	formatting := slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // see above
	logged := slox.Into(context.Background(), formatting)

	return []benchContext{
		{benchInRequest, lakta.WithRequestID(logged, benchKnownID)},
		{benchNoRequest, logged},
	}
}

func benchModuleBus(b *testing.B, options ...bus.Option) *bus.Bus {
	b.Helper()

	ctx := lakta.NewContext(context.Background())
	m := bus.NewModule(options...)
	testza.AssertNoError(b, lakta.InitModule(ctx, m))
	b.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	events, err := lakta.Invoke[*bus.Bus](ctx)
	testza.AssertNoError(b, err)

	return events
}

// publishAndWait publishes one event to an async subscriber of events and
// waits until its handler has run.
func publishAndWait(ctx context.Context, b *testing.B, events *bus.Bus) {
	b.Helper()

	done := make(chan struct{}, 1)
	bus.SubscribeAsync(events, func(context.Context, userCreated) error {
		done <- struct{}{}
		return nil
	})

	b.ReportAllocs()
	for b.Loop() {
		if err := bus.Publish(ctx, events, userCreated{ID: 1}); err != nil {
			b.Fatal(err)
		}
		<-done
	}
}

// BenchmarkPublishAsync is one event delivered to one async subscriber:
// through a plain channel and goroutine (the hand-off alone), through a bus
// built with NewBus, through a module's bus, and through that with a default
// slot emptied at a time.
func BenchmarkPublishAsync(b *testing.B) {
	for _, c := range benchContexts() {
		b.Run(benchBare+"/"+c.name, func(b *testing.B) {
			queue, done := make(chan userCreated, 1), make(chan struct{}, 1)
			defer close(queue)

			go func() {
				for range queue {
					done <- struct{}{}
				}
			}()

			b.ReportAllocs()
			for b.Loop() {
				queue <- userCreated{ID: 1}
				<-done
			}
		})

		b.Run("NewBus/"+c.name, func(b *testing.B) {
			events := bus.NewBus(0)
			defer func() { _ = events.Close(context.Background()) }()

			publishAndWait(c.ctx, b, events)
		})

		variants := []struct {
			name    string
			options []bus.Option
		}{
			{benchDefaults, nil},
			{benchWithout + lakta.SlotTelemetry.String(), []bus.Option{bus.ReplaceSlot(lakta.SlotTelemetry)}},
			{benchWithout + lakta.SlotRequestID.String(), []bus.Option{bus.ReplaceSlot(lakta.SlotRequestID)}},
			{benchWithout + lakta.SlotErrorBoundary.String(), []bus.Option{bus.ReplaceSlot(lakta.SlotErrorBoundary)}},
			{benchWithout + lakta.SlotRecovery.String(), []bus.Option{bus.ReplaceSlot(lakta.SlotRecovery)}},
		}
		for _, variant := range variants {
			b.Run(variant.name+"/"+c.name, func(b *testing.B) {
				publishAndWait(c.ctx, b, benchModuleBus(b, variant.options...))
			})
		}
	}
}

// BenchmarkPublishSync is one event delivered to one sync subscriber, which
// runs in the publisher's goroutine and outside the pipeline.
func BenchmarkPublishSync(b *testing.B) {
	events := bus.NewBus(0)
	bus.Subscribe(events, func(context.Context, userCreated) error { return nil })

	ctx := context.Background()

	b.ReportAllocs()
	for b.Loop() {
		if err := bus.Publish(ctx, events, userCreated{ID: 1}); err != nil {
			b.Fatal(err)
		}
	}
}
