package grpcclient_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
)

const authEntry = "auth"

func insecureTarget(addr string) grpcclient.Option {
	return func(c *grpcclient.Config) {
		c.Target = addr
		c.Insecure = true
	}
}

func maxDeadline(d time.Duration) grpcclient.Option {
	return func(c *grpcclient.Config) { c.MaxDeadline = d }
}

func TestSlots_OrderFollowsTheSlotsNotTheOptions(t *testing.T) {
	t.Parallel()

	calls := newCallLog()
	client := healthClient(t, startTestGRPCServer(t),
		grpcclient.WithUnaryInterceptor(calls.unary("user")),
		grpcclient.WithStreamInterceptor(calls.stream("user")),
		grpcclient.WithSlot(lakta.ClientSlotAuth, grpcclient.Interceptors{Unary: calls.unary(authEntry), Stream: calls.stream(authEntry)}),
		grpcclient.WithSlot(lakta.ClientSlotDeadline, calls.unary("deadline")),
		grpcclient.WithSlot(lakta.ClientSlotResilience, calls.unary("resilience")),
		grpcclient.WithSlot(lakta.ClientSlotResilience, calls.unary("resilience 2")),
		grpcclient.WithSlot(lakta.ClientSlotErrorMapping, calls.unary("error mapping")),
		grpcclient.WithSlot(lakta.ClientSlotRequestID, calls.stream("request id")),
		grpcclient.WithSlot(lakta.ClientSlotTelemetry, calls.unary("telemetry")),
	)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"telemetry", "error mapping", "resilience", "resilience 2", "deadline", authEntry, "user"}, calls.take())

	_, err = client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"request id", authEntry, "user"}, calls.take())
}

func TestSlots_ReplaceSlotDiscardsEarlierEntries(t *testing.T) {
	t.Parallel()

	calls := newCallLog()
	client := healthClient(t, startTestGRPCServer(t),
		grpcclient.WithUnaryInterceptor(calls.unary("discarded")),
		grpcclient.ReplaceSlot(lakta.ClientSlotUser, calls.unary("first"), calls.unary("second")),
		grpcclient.WithSlot(lakta.ClientSlotUser, calls.unary("third")),
	)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"first", "second", "third"}, calls.take())
}

func TestSlots_ConstructorEntryTakesItsDependencyFromDI(t *testing.T) {
	t.Parallel()

	calls := newCallLog()
	h := testkit.WithValue(testkit.NewHarness(t), calls)

	client := healthClientIn(t, h, startTestGRPCServer(t),
		grpcclient.WithSlot(lakta.ClientSlotAuth, func(l *callLog) grpcclient.Interceptors {
			return grpcclient.Interceptors{Unary: l.unary(authEntry), Stream: l.stream(authEntry)}
		}),
		grpcclient.WithSlot(lakta.ClientSlotResilience, func(l *callLog) (grpc.UnaryClientInterceptor, error) {
			return l.unary("resilience"), nil
		}),
		grpcclient.WithSlot(lakta.ClientSlotUser, func() grpc.StreamClientInterceptor { return nil }),
	)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"resilience", authEntry}, calls.take())

	_, err = client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{authEntry}, calls.take())
}

func TestSlots_ConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := grpcclient.NewModule(grpcclient.WithSlot(lakta.ClientSlotAuth, func(l *callLog) grpc.UnaryClientInterceptor { return l.unary("") }))
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(m).Validate(), lakta.ErrUnmetDependency))
}

func TestSlots_RequiredEmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	addr := startTestGRPCServer(t)
	initErr := func(options ...grpcclient.Option) error {
		m := grpcclient.NewModule(append([]grpcclient.Option{insecureTarget(addr)}, options...)...)
		err := lakta.InitModule(testkit.NewHarness(t).Ctx(), m)
		if err == nil {
			t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
		}
		return err //nolint:wrapcheck // the test asserts on it
	}

	err := initErr(grpcclient.WithRequiredSlots(lakta.ClientSlotAuth, lakta.ClientSlotResilience))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth, resilience")

	// A default that was removed, or that a setting turns off, leaves its slot empty.
	testza.AssertNotNil(t, initErr(grpcclient.ReplaceSlot(lakta.ClientSlotRequestID), grpcclient.WithRequiredSlots(lakta.ClientSlotRequestID)))
	testza.AssertNotNil(t, initErr(maxDeadline(0), grpcclient.WithRequiredSlots(lakta.ClientSlotDeadline)))

	calls := newCallLog()
	testza.AssertNil(t, initErr(
		grpcclient.WithRequiredSlots(lakta.ClientSlotAuth, lakta.ClientSlotDeadline, lakta.ClientSlotTelemetry),
		grpcclient.WithSlot(lakta.ClientSlotAuth, calls.unary(authEntry)),
	))
}

func TestSlots_PanicOnWhatASlotCannotHold(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { grpcclient.WithSlot(lakta.ClientSlotUser, 42) })
	testza.AssertPanics(t, func() { grpcclient.WithSlot(lakta.ClientSlotUser, newCallLog) })
	testza.AssertPanics(t, func() { grpcclient.ReplaceSlot(lakta.ClientSlotAuth, &rpcCounter{}) })
	testza.AssertNotPanics(t, func() { grpcclient.WithSlot(lakta.ClientSlotUser, nil) })
}

// rpcCounter is a stats.Handler counting the RPCs it is told about.
type rpcCounter struct{ rpcs atomic.Int32 }

func (h *rpcCounter) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	h.rpcs.Add(1)
	return ctx
}

func (*rpcCounter) HandleRPC(context.Context, stats.RPCStats) {}

func (*rpcCounter) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (*rpcCounter) HandleConn(context.Context, stats.ConnStats) {}

func TestSlots_TelemetryHoldsStatsHandlers(t *testing.T) {
	t.Parallel()

	added, constructed := &rpcCounter{}, &rpcCounter{}
	client := healthClient(t, startTestGRPCServer(t),
		grpcclient.ReplaceSlot(lakta.ClientSlotTelemetry, added),
		grpcclient.WithSlot(lakta.ClientSlotTelemetry, func() stats.Handler { return constructed }),
	)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, int32(1), added.rpcs.Load())
	testza.AssertEqual(t, int32(1), constructed.rpcs.Load())
}

// deadlineProbe records the deadline each attempt reaches the user slot with;
// the zero time stands for no deadline.
type deadlineProbe struct {
	mu   sync.Mutex
	seen []time.Time
}

func (p *deadlineProbe) record(ctx context.Context) {
	deadline, _ := ctx.Deadline()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, deadline)
}

func (p *deadlineProbe) take() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := p.seen
	p.seen = nil
	return seen
}

func (p *deadlineProbe) options() grpcclient.Option {
	return grpcclient.WithSlot(lakta.ClientSlotUser, grpcclient.Interceptors{
		Unary: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			p.record(ctx)
			return invoker(ctx, method, req, reply, cc, opts...)
		},
		Stream: func(
			ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption,
		) (grpc.ClientStream, error) {
			p.record(ctx)
			return streamer(ctx, desc, cc, method, opts...)
		},
	})
}

func TestDeadline_CapsUnaryCallsAtMaxDeadline(t *testing.T) {
	t.Parallel()

	probe := &deadlineProbe{}
	client := healthClient(t, startTestGRPCServer(t), maxDeadline(2*time.Second), probe.options())

	start := time.Now()
	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	seen := probe.take()
	testza.AssertLen(t, seen, 1)
	testza.AssertFalse(t, seen[0].IsZero(), "a call without a deadline gets the cap")
	testza.AssertFalse(t, seen[0].After(time.Now().Add(2*time.Second)))
	testza.AssertFalse(t, seen[0].Before(start.Add(2*time.Second)))

	// A longer caller deadline is cut down to the cap.
	long, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	_, err = client.Check(long, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertFalse(t, probe.take()[0].After(time.Now().Add(2*time.Second)))
}

func TestDeadline_AShorterCallerDeadlineWins(t *testing.T) {
	t.Parallel()

	probe := &deadlineProbe{}
	client := healthClient(t, startTestGRPCServer(t), maxDeadline(time.Minute), probe.options())

	short, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	want, _ := short.Deadline()

	_, err := client.Check(short, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []time.Time{want}, probe.take())
}

func TestDeadline_DefaultsTo30sAndZeroMeansNoCap(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, 30*time.Second, grpcclient.NewDefaultConfig().MaxDeadline)

	probe := &deadlineProbe{}
	client := healthClient(t, startTestGRPCServer(t), maxDeadline(0), probe.options())

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []time.Time{{}}, probe.take())
}

func TestDeadline_StreamsAreNotCapped(t *testing.T) {
	t.Parallel()

	probe := &deadlineProbe{}
	client := healthClient(t, startTestGRPCServer(t), maxDeadline(time.Second), probe.options())

	_, err := client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []time.Time{{}}, probe.take())
}

func TestDeadline_MaxDeadlineIsAConfigKey(t *testing.T) {
	t.Parallel()

	probe := &deadlineProbe{}
	data := map[string]any{"modules": map[string]any{"grpc": map[string]any{"client": map[string]any{
		"default": map[string]any{"target": startTestGRPCServer(t), "insecure": true, "max_deadline": "2s"},
	}}}}

	s := testkit.NewSlice(t, grpcclient.NewModule(grpcclient.WithClient(healthpb.NewHealthClient), probe.options())).WithConfig(data).Start()

	_, err := testkit.Get[healthpb.HealthClient](s).Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	seen := probe.take()
	testza.AssertLen(t, seen, 1)
	testza.AssertFalse(t, seen[0].IsZero())
	testza.AssertFalse(t, seen[0].After(time.Now().Add(2*time.Second)))
}

func TestResilienceSlot_EachAttemptGetsItsOwnDeadline(t *testing.T) {
	t.Parallel()

	// A retry: the second attempt starts later, so a deadline set inside the
	// resilience slot ends later too. One shared by both would be equal.
	retry := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		_ = invoker(ctx, method, req, reply, cc, opts...)
		time.Sleep(10 * time.Millisecond)
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	probe := &deadlineProbe{}
	client := healthClient(t, startTestGRPCServer(t),
		probe.options(),
		maxDeadline(time.Minute),
		grpcclient.WithSlot(lakta.ClientSlotResilience, retry),
	)

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	seen := probe.take()
	testza.AssertLen(t, seen, 2)
	testza.AssertTrue(t, seen[1].After(seen[0]), "the second attempt runs under the first one's deadline")
}
