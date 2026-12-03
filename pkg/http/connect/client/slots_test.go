package connectclient_test

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	connectclient "github.com/Vilsol/lakta/pkg/http/connect/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

// callLog records which interceptors a call passed through, in order.
type callLog struct {
	mu    sync.Mutex
	names []string
}

func (l *callLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
}

func (l *callLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	names := l.names
	l.names = nil
	return names
}

func (l *callLog) named(name string) connect.Interceptor { //nolint:ireturn // what a slot holds
	return probe(func(context.Context) { l.add(name) })
}

// probe is an interceptor that looks at the context of every unary and
// streaming call passing through it.
type probe func(ctx context.Context)

func (p probe) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		p(ctx)
		return next(ctx, req)
	}
}

func (p probe) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		p(ctx)
		return next(ctx, spec)
	}
}

func (probe) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

func token(t *testing.T) context.Context {
	t.Helper()
	return connectclient.WithToken(t.Context(), "t")
}

func TestSlots_OrderFollowsTheSlotsNotTheOptions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	calls := &callLog{}
	c := e.client(t,
		connectclient.WithSlot(lakta.ClientSlotUser, calls.named("user")),
		connectclient.WithSlot(lakta.ClientSlotAuth, calls.named("auth")),
		connectclient.WithSlot(lakta.ClientSlotDeadline, calls.named("deadline")),
		connectclient.WithSlot(lakta.ClientSlotResilience, calls.named("resilience")),
		connectclient.WithSlot(lakta.ClientSlotResilience, calls.named("resilience 2")),
		connectclient.WithSlot(lakta.ClientSlotErrorMapping, calls.named("error mapping")),
		connectclient.WithSlot(lakta.ClientSlotRequestID, calls.named("request id")),
		connectclient.WithSlot(lakta.ClientSlotTelemetry, calls.named("telemetry")),
	)
	want := []string{"telemetry", "request id", "error mapping", "resilience", "resilience 2", "deadline", "auth", "user"}

	testza.AssertNil(t, call(token(t), c))
	testza.AssertEqual(t, want, calls.take())

	testza.AssertNil(t, callStream(token(t), c))
	testza.AssertEqual(t, want, calls.take())
}

func TestSlots_ReplaceSlotDiscardsEarlierEntries(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	calls := &callLog{}
	c := e.client(t,
		connectclient.WithSlot(lakta.ClientSlotUser, calls.named("discarded")),
		connectclient.ReplaceSlot(lakta.ClientSlotUser, calls.named("first"), calls.named("second")),
		connectclient.WithSlot(lakta.ClientSlotUser, calls.named("third")),
	)

	testza.AssertNil(t, call(token(t), c))
	testza.AssertEqual(t, []string{"first", "second", "third"}, calls.take())
}

func TestSlots_ReplacingTheRequestIDSlotStopsForwarding(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	c := e.client(t, connectclient.ReplaceSlot(lakta.ClientSlotRequestID))
	testza.AssertNil(t, call(lakta.WithRequestID(token(t), requestID), c))
	testza.AssertEqual(t, "", e.down.last().Get(connectmod.RequestIDHeader))

	testza.AssertNil(t, callStream(lakta.WithRequestID(token(t), requestID), c))
	testza.AssertEqual(t, "", e.down.last().Get(connectmod.RequestIDHeader))
}

func TestSlots_ReplacingErrorMappingHandsDownstreamErrorsOn(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.fail = connect.CodeNotFound

	c := e.client(t, connectclient.ReplaceSlot(lakta.ClientSlotErrorMapping))
	for _, err := range []error{call(token(t), c), callStream(token(t), c)} {
		_, bare := err.(*connect.Error) //nolint:errorlint // the returned error itself must be Connect's
		testza.AssertTrue(t, bare)
		testza.AssertEqual(t, connect.CodeNotFound, connect.CodeOf(err))
		testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	}
}

func TestSlots_ReplacingAuthDropsTheCredentialChoice(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	testza.AssertNil(t, call(t.Context(), e.client(t, connectclient.ReplaceSlot(lakta.ClientSlotAuth))))
	testza.AssertEqual(t, "", e.down.last().Get("Authorization"))

	apiKey := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "ApiKey k-1")
			return next(ctx, req)
		}
	})
	testza.AssertNil(t, call(t.Context(), e.client(t, connectclient.ReplaceSlot(lakta.ClientSlotAuth, apiKey))))
	testza.AssertEqual(t, "ApiKey k-1", e.down.last().Get("Authorization"))
}

func TestSlots_MissingCredentialsStayInternalThroughErrorMapping(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	// The credentials sit inside error mapping, which must not mistake their
	// failure for a transient downstream one.
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.FromError(call(t.Context(), e.client(t))).Code)
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.FromError(callStream(t.Context(), e.client(t))).Code)
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestSlots_ConstructorEntryTakesItsDependencyFromDI(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	calls := &callLog{}
	h := testkit.WithValue(testkit.NewHarness(t), calls)
	c := e.clientIn(t, h,
		connectclient.WithSlot(lakta.ClientSlotUser, func(l *callLog) (connect.Interceptor, error) { return l.named("user"), nil }),
		connectclient.WithSlot(lakta.ClientSlotResilience, func(l *callLog) connect.Interceptor { return l.named("resilience") }),
		connectclient.WithSlot(lakta.ClientSlotUser, func() connect.Interceptor { return nil }),
	)

	testza.AssertNil(t, call(token(t), c))
	testza.AssertEqual(t, []string{"resilience", "user"}, calls.take())

	unmet := connectclient.NewModule(connectclient.WithSlot(lakta.ClientSlotUser, func(l *callLog) connect.Interceptor { return l.named("") }))
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(unmet).Validate(), lakta.ErrUnmetDependency))
}

func TestSlots_RequiredEmptySlotFailsInit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	initErr := func(opts ...connectclient.Option) error {
		return lakta.InitModule(testkit.NewHarness(t).Ctx(), e.module(opts...))
	}

	err := initErr(connectclient.WithRequiredSlots(lakta.ClientSlotResilience, lakta.ClientSlotUser))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: resilience, user")

	// A default that was removed, or that a setting turns off, leaves its slot empty.
	testza.AssertNotNil(t, initErr(connectclient.ReplaceSlot(lakta.ClientSlotAuth), connectclient.WithRequiredSlots(lakta.ClientSlotAuth)))
	testza.AssertNotNil(t, initErr(func(c *connectclient.Config) { c.MaxDeadline = 0 }, connectclient.WithRequiredSlots(lakta.ClientSlotDeadline)))

	testza.AssertNil(t, initErr(
		connectclient.WithRequiredSlots(lakta.ClientSlotAuth, lakta.ClientSlotDeadline, lakta.ClientSlotResilience),
		connectclient.WithSlot(lakta.ClientSlotResilience, (&callLog{}).named("resilience")),
	))
}

func TestSlots_PanicOnWhatASlotCannotHold(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { connectclient.WithSlot(lakta.ClientSlotUser, 42) })
	testza.AssertPanics(t, func() { connectclient.ReplaceSlot(lakta.ClientSlotUser, func() *callLog { return nil }) })
	testza.AssertNotPanics(t, func() { connectclient.WithSlot(lakta.ClientSlotUser, nil) })
}

func TestSlots_ClientIPIsForwardedWhateverTheSlotsHold(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	c := e.client(t,
		connectclient.ReplaceSlot(lakta.ClientSlotTelemetry),
		connectclient.ReplaceSlot(lakta.ClientSlotRequestID),
		connectclient.ReplaceSlot(lakta.ClientSlotErrorMapping),
		connectclient.ReplaceSlot(lakta.ClientSlotDeadline),
		connectclient.ReplaceSlot(lakta.ClientSlotAuth),
	)

	ctx := connectmod.WithClientIP(t.Context(), netip.MustParseAddr("203.0.113.9"))
	testza.AssertNil(t, call(ctx, c))
	testza.AssertEqual(t, "203.0.113.9", e.down.last().Get("X-Client-IP"))
	testza.AssertEqual(t, "", e.down.last().Get("Connect-Timeout-Ms"))
}

func TestResilienceSlot_EachAttemptGetsItsOwnDeadlineAndTheRawError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.fail = connect.CodeUnavailable

	// A retry: the second attempt starts later, so a deadline set inside the
	// resilience slot ends later too. One shared by both would be equal.
	var firstFailure error
	retry := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			_, firstFailure = next(ctx, req)
			time.Sleep(10 * time.Millisecond)
			return next(ctx, req)
		}
	})

	var deadlines []time.Time
	c := e.client(t,
		connectclient.WithSlot(lakta.ClientSlotUser, probe(func(ctx context.Context) {
			deadline, _ := ctx.Deadline()
			deadlines = append(deadlines, deadline)
		})),
		connectclient.WithSlot(lakta.ClientSlotResilience, retry),
	)

	err := call(token(t), c)

	testza.AssertEqual(t, int32(2), e.down.calls.Load())
	testza.AssertLen(t, deadlines, 2)
	testza.AssertFalse(t, deadlines[0].IsZero())
	testza.AssertTrue(t, deadlines[1].After(deadlines[0]), "the second attempt runs under the first one's deadline")

	// The policy decides on what the downstream said; the caller gets it mapped.
	_, bare := firstFailure.(*connect.Error) //nolint:errorlint // the attempt's error itself must be Connect's
	testza.AssertTrue(t, bare)
	testza.AssertEqual(t, connect.CodeUnavailable, connect.CodeOf(firstFailure))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.FromError(err).Code)
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.DownstreamCode(err))
}
