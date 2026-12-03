package lakta_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
)

const (
	benchBare     = "bare"
	benchDefaults = "defaults"
	benchWithout  = "no-"
	benchReplica  = "replica"
	benchKnownID  = "0192b7a4-7c1e-7d0a-9a5e-3f1c2b4d5e6f"
)

// formattingLogger writes nowhere but still formats: with slog.DiscardHandler
// every level is off and deriving a logger costs nothing, which would hide
// what the request ID and the failure log cost under a real handler.
func formattingLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // slog.DiscardHandler would skip the formatting being measured
}

func benchTask() lakta.Task {
	return lakta.Task{Kind: lakta.TaskPool, Name: "emails", Instance: lakta.DefaultInstance}
}

func succeedTask(context.Context) error { return nil }

func failTask(context.Context) error { return errTask }

// slotsRunner builds DefaultTaskSlots with the given slots emptied.
func slotsRunner(tb testing.TB, emptied ...lakta.Slot) lakta.TaskRunner {
	tb.Helper()

	slots := lakta.DefaultTaskSlots()
	for _, slot := range emptied {
		slots.Replace(slot)
	}

	runner, err := lakta.BuildTaskRunner(lakta.NewContext(context.Background()), slots)
	testza.AssertNoError(tb, err)

	return runner
}

// BenchmarkTaskRunner runs a task through no pipeline, through the default
// one, and through the default one with a slot emptied at a time. "ok" is a
// task nothing started (it gets a new request ID), "ok-in-request" one whose
// context already carries an ID, "fail" one that returns an error.
func BenchmarkTaskRunner(b *testing.B) {
	logged := slox.Into(context.Background(), formattingLogger())
	inRequest := lakta.WithRequestID(logged, benchKnownID)

	runners := []struct {
		name   string
		runner lakta.TaskRunner
	}{
		{benchBare, lakta.TaskRunner{}},
		{benchDefaults, lakta.DefaultTaskRunner()},
		{"default-slots", slotsRunner(b)},
		{benchWithout + lakta.SlotRequestID.String(), slotsRunner(b, lakta.SlotRequestID)},
		{benchWithout + lakta.SlotErrorBoundary.String(), slotsRunner(b, lakta.SlotErrorBoundary)},
		{benchWithout + lakta.SlotRecovery.String(), slotsRunner(b, lakta.SlotRecovery)},
	}

	cases := []struct {
		name string
		ctx  context.Context //nolint:containedctx // one context per benchmark case
		fn   func(context.Context) error
	}{
		{"ok", logged, succeedTask},
		{"ok-in-request", inRequest, succeedTask},
		{"fail", logged, failTask},
	}

	task := benchTask()

	for _, r := range runners {
		for _, c := range cases {
			b.Run(r.name+"/"+c.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_ = r.runner.Run(c.ctx, task, c.fn)
				}
			})
		}
	}

	// What the pool, the bus and the scheduler call: Run behind a last panic guard.
	b.Run(benchDefaults+"/ok-guarded", func(b *testing.B) {
		runner := lakta.DefaultTaskRunner()

		b.ReportAllocs()
		for b.Loop() {
			_ = runner.RunGuarded(logged, task, succeedTask)
		}
	})
}

func BenchmarkNewRequestID(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = lakta.NewRequestID()
	}
}

// BenchmarkWithRequestID derives the request-scoped context and logger, which
// every transport does once per request.
func BenchmarkWithRequestID(b *testing.B) {
	for _, logger := range []struct {
		name   string
		logger *slog.Logger
	}{
		{"log-json", formattingLogger()},
		{"log-off", slog.New(slog.DiscardHandler)},
	} {
		b.Run(logger.name, func(b *testing.B) {
			ctx := slox.Into(context.Background(), logger.logger)

			b.ReportAllocs()
			for b.Loop() {
				_ = lakta.WithRequestID(ctx, benchKnownID)
			}
		})
	}
}

// BenchmarkJoinContext is what a transport pays to hand a handler the request
// context extended with the runtime's.
func BenchmarkJoinContext(b *testing.B) {
	base, cancel := context.WithCancel(lakta.NewContext(context.Background()))
	defer cancel()

	b.ReportAllocs()
	for b.Loop() {
		_, release := lakta.JoinContext(base, context.Background())
		release()
	}
}

// runtimeContext returns the context a runtime hands its modules, holding two
// instances of *pool (default and replica) and a single *registry.
func runtimeContext(tb testing.TB) context.Context {
	tb.Helper()

	type probed struct{}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var captured context.Context

	err := lakta.NewRuntime(
		newPoolModule(lakta.DefaultInstance),
		newPoolModule(benchReplica),
		registryModule{},
		lakta.Provide(func(ctx context.Context, _ *pool, _ *registry) *probed {
			captured = ctx //nolint:fatcontext // the benchmark needs the context the runtime built
			cancel()

			return &probed{}
		}),
	).RunContext(runCtx)
	testza.AssertNoError(tb, err)
	testza.AssertNotNil(tb, captured)

	return captured
}

// requestContext is the runtime context as a handler sees it: joined with the
// request's and carrying the request ID and its logger.
func requestContext(tb testing.TB, runtime context.Context) context.Context {
	tb.Helper()

	joined, release := lakta.JoinContext(slox.Into(runtime, formattingLogger()), context.Background())
	tb.Cleanup(release)

	return lakta.WithRequestID(joined, benchKnownID)
}

// BenchmarkInvoke looks a dependency up the way per-request code does, on the
// runtime's own context and on one as deep as a handler's.
func BenchmarkInvoke(b *testing.B) {
	runtime := runtimeContext(b)

	for _, c := range []struct {
		name string
		ctx  context.Context //nolint:containedctx // one context per benchmark case
	}{
		{"runtime-ctx", runtime},
		{"request-ctx", requestContext(b, runtime)},
	} {
		b.Run(c.name+"/Invoke", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := lakta.Invoke[*registry](c.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(c.name+"/Invoke-default-of-two", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := lakta.Invoke[*pool](c.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(c.name+"/InvokeNamed", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := lakta.InvokeNamed[*pool](c.ctx, benchReplica); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(c.name+"/InvokeNamed-unnamed", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := lakta.InvokeNamed[*pool](c.ctx, ""); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(c.name+"/Instances", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := lakta.Invoke[lakta.Instances[*pool]](c.ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
