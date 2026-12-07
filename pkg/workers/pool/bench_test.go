package pool_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/workers/pool"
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

// benchContexts are the two submitters a pool sees: a request, whose ID the
// task keeps, and code nothing started, whose task gets a new one. The logger
// writes nowhere but still formats; with slog.DiscardHandler deriving the
// task's logger would cost nothing.
func benchContexts() []benchContext {
	// A real handler: slog.DiscardHandler would skip the formatting being measured.
	formatting := slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // see above
	logged := slox.Into(context.Background(), formatting)

	return []benchContext{
		{benchInRequest, lakta.WithRequestID(logged, benchKnownID)},
		{benchNoRequest, logged},
	}
}

func benchModulePool(b *testing.B, options ...pool.Option) *pool.Pool {
	b.Helper()

	ctx := lakta.NewContext(context.Background())
	m := pool.NewModule(append(options, pool.WithPool(emails, pool.PoolConfig{Workers: 1}))...)
	testza.AssertNoError(b, lakta.InitModule(ctx, m))
	b.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	reg, err := lakta.Invoke[*pool.Registry](ctx)
	testza.AssertNoError(b, err)
	p, err := reg.Get(emails)
	testza.AssertNoError(b, err)

	return p
}

// roundTrip submits a task and waits until it has run.
func roundTrip(b *testing.B, submit func(fn func(context.Context) error) error) {
	b.Helper()

	done := make(chan struct{}, 1)
	fn := func(context.Context) error {
		done <- struct{}{}
		return nil
	}

	b.ReportAllocs()
	for b.Loop() {
		if err := submit(fn); err != nil {
			b.Fatal(err)
		}
		<-done
	}
}

// BenchmarkSubmit is a Submit round trip on one worker: through a plain
// channel and goroutine (the hand-off alone), through a pool built with New,
// through a module's pool, and through that with a default slot emptied at a
// time.
func BenchmarkSubmit(b *testing.B) {
	for _, c := range benchContexts() {
		b.Run(benchBare+"/"+c.name, func(b *testing.B) {
			queue := make(chan func(context.Context) error, 1)
			defer close(queue)

			go func() {
				for fn := range queue {
					_ = fn(c.ctx)
				}
			}()

			roundTrip(b, func(fn func(context.Context) error) error {
				queue <- fn
				return nil
			})
		})

		b.Run("New/"+c.name, func(b *testing.B) {
			p := pool.New(pool.PoolConfig{Workers: 1})
			defer func() { _ = p.Close(context.Background()) }()

			roundTrip(b, func(fn func(context.Context) error) error { return p.Submit(c.ctx, fn) })
		})

		variants := []struct {
			name    string
			options []pool.Option
		}{
			{benchDefaults, nil},
			{benchWithout + lakta.SlotTelemetry.String(), []pool.Option{pool.ReplaceSlot(lakta.SlotTelemetry)}},
			{benchWithout + lakta.SlotRequestID.String(), []pool.Option{pool.ReplaceSlot(lakta.SlotRequestID)}},
			{benchWithout + lakta.SlotErrorBoundary.String(), []pool.Option{pool.ReplaceSlot(lakta.SlotErrorBoundary)}},
			{benchWithout + lakta.SlotRecovery.String(), []pool.Option{pool.ReplaceSlot(lakta.SlotRecovery)}},
		}
		for _, variant := range variants {
			b.Run(variant.name+"/"+c.name, func(b *testing.B) {
				p := benchModulePool(b, variant.options...)

				roundTrip(b, func(fn func(context.Context) error) error { return p.Submit(c.ctx, fn) })
			})
		}
	}
}

// BenchmarkSubmitResult is the round trip of a task whose result is awaited.
func BenchmarkSubmitResult(b *testing.B) {
	for _, c := range benchContexts() {
		b.Run(benchDefaults+"/"+c.name, func(b *testing.B) {
			p := benchModulePool(b)
			fn := func(context.Context) (int, error) { return 1, nil }

			b.ReportAllocs()
			for b.Loop() {
				future, err := pool.SubmitResult(c.ctx, p, fn)
				if err != nil {
					b.Fatal(err)
				}
				if _, err = future.Get(c.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
