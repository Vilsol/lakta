package grpcserver_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/samber/oops"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
)

var errForeign = errors.New("driver: no rows")

func local(c *grpcserver.Config) {
	c.Host = loopbackHost
	c.Port = 0
}

// funcHealthServer answers both RPC kinds with whatever the test supplies.
type funcHealthServer struct {
	healthpb.UnimplementedHealthServer

	err error
}

func (s funcHealthServer) Check(context.Context, *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	return &healthpb.HealthCheckResponse{}, s.err
}

func (s funcHealthServer) Watch(*healthpb.HealthCheckRequest, healthpb.Health_WatchServer) error {
	return s.err
}

// trace records which probes a call passed through, in order.
type trace struct {
	mu    sync.Mutex
	names []string
}

func (r *trace) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
}

func (r *trace) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := r.names
	r.names = nil
	return names
}

func (r *trace) unary(name string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		r.add(name)
		return handler(ctx, req)
	}
}

func (r *trace) stream(name string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		r.add(name)
		return handler(srv, ss)
	}
}

func (r *trace) pair(name string) grpcserver.Interceptors {
	return grpcserver.Interceptors{Unary: r.unary(name), Stream: r.stream(name)}
}

// rejecting stands in for a limiter: it answers with a native status itself.
func rejecting(code codes.Code, msg string) grpcserver.Interceptors {
	return grpcserver.Interceptors{
		Unary: func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
			return nil, status.Error(code, msg)
		},
		Stream: func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error {
			return status.Error(code, msg)
		},
	}
}

func start(t *testing.T, service healthpb.HealthServer, options ...grpcserver.Option) healthpb.HealthClient { //nolint:ireturn
	t.Helper()

	m := grpcserver.NewModule(append([]grpcserver.Option{local, grpcserver.WithService(&healthpb.Health_ServiceDesc, service)}, options...)...)
	testkit.NewRuntimeHarness(t, m)

	return dialServer(t, m)
}

func check(t *testing.T, client healthpb.HealthClient) *status.Status {
	t.Helper()

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{})

	return status.Convert(err)
}

func watch(t *testing.T, client healthpb.HealthClient) *status.Status {
	t.Helper()

	stream, err := client.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, err = stream.Recv()

	return status.Convert(err)
}

func initError(t *testing.T, options ...grpcserver.Option) error {
	t.Helper()
	return lakta.InitModule(lakta.NewContext(t.Context()), grpcserver.NewModule(options...)) //nolint:wrapcheck // tests assert on the module's own error
}

func TestSlots_RunInSlotOrderWhateverTheOptionOrder(t *testing.T) {
	t.Parallel()

	outerToInner := []grpcserver.Slot{
		grpcserver.SlotTelemetry, grpcserver.SlotRequestID, grpcserver.SlotAccessLog, grpcserver.SlotErrorBoundary,
		grpcserver.SlotRecovery, grpcserver.SlotLimits, grpcserver.SlotDeadline, grpcserver.SlotAuth, grpcserver.SlotAuthz,
		grpcserver.SlotValidate, grpcserver.SlotUser,
	}

	var calls trace

	want := make([]string, 0, len(outerToInner))
	options := make([]grpcserver.Option, 0, len(outerToInner))
	for _, slot := range outerToInner {
		want = append(want, slot.String())
	}
	for _, slot := range slices.Backward(outerToInner) {
		options = append(options, grpcserver.WithSlot(slot, calls.pair(slot.String())))
	}

	client := start(t, funcHealthServer{}, options...)

	testza.AssertEqual(t, codes.OK, check(t, client).Code())
	testza.AssertEqual(t, want, calls.take())

	watch(t, client)
	testza.AssertEqual(t, want, calls.take())
}

func TestSlots_EntriesInOneSlotRunInTheOrderGiven(t *testing.T) {
	t.Parallel()

	var calls trace
	client := start(t, funcHealthServer{},
		grpcserver.WithSlot(grpcserver.SlotAuth, calls.pair("auth 1")),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.pair("limits 1")),
		grpcserver.WithSlot(grpcserver.SlotAuth, calls.pair("auth 2")),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.pair("limits 2")),
	)

	check(t, client)
	testza.AssertEqual(t, []string{"limits 1", "limits 2", "auth 1", "auth 2"}, calls.take())
}

func TestSlots_AcceptNativeValuesAndConstructors(t *testing.T) {
	t.Parallel()

	var calls trace
	client := start(t, funcHealthServer{},
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.unary("bare unary")),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.stream("bare stream")),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.pair("pair")),
		grpcserver.WithSlot(grpcserver.SlotLimits, func() (grpc.UnaryServerInterceptor, error) { return calls.unary("built unary"), nil }),
		grpcserver.WithSlot(grpcserver.SlotLimits, func(context.Context) grpc.StreamServerInterceptor { return calls.stream("built stream") }),
		// An anonymous struct of the same shape is how add-ons that must not import this package return a pair.
		grpcserver.WithSlot(grpcserver.SlotLimits, func() struct {
			Unary  grpc.UnaryServerInterceptor
			Stream grpc.StreamServerInterceptor
		} {
			return calls.pair("built pair")
		}),
		grpcserver.WithSlot(grpcserver.SlotLimits, func() grpcserver.Interceptors { return grpcserver.Interceptors{} }),
		grpcserver.WithSlot(grpcserver.SlotLimits, nil),
		grpcserver.WithUnaryInterceptor(calls.unary("user unary")),
		grpcserver.WithStreamInterceptor(calls.stream("user stream")),
	)

	check(t, client)
	testza.AssertEqual(t, []string{"bare unary", "pair", "built unary", "built pair", "user unary"}, calls.take())

	watch(t, client)
	testza.AssertEqual(t, []string{"bare stream", "pair", "built stream", "built pair", "user stream"}, calls.take())
}

func TestSlots_PanicOnWrongShape(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { grpcserver.WithSlot(grpcserver.SlotUser, 42) })
	testza.AssertPanics(t, func() { grpcserver.WithSlot(grpcserver.SlotUser, newStatusSource) })
	testza.AssertPanics(t, func() { grpcserver.ReplaceSlot(grpcserver.SlotUser, func() {}) })
	// A stats handler observes the transport, so it has no place among the interceptors.
	testza.AssertPanics(t, func() { grpcserver.WithSlot(grpcserver.SlotAccessLog, &countingStats{}) })
}

func TestSlots_ConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(grpcserver.WithSlot(grpcserver.SlotAuthz, func(*statusSource) grpcserver.Interceptors {
		return grpcserver.Interceptors{}
	}))

	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "statusSource")
}

func TestSlots_ConstructorReceivesDependenciesFromALaterModule(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(local,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, newInjectedHealthServer),
		grpcserver.WithSlot(grpcserver.SlotAuthz, func(source *statusSource) grpcserver.Interceptors {
			return grpcserver.Interceptors{Unary: newStatusInterceptor(source), Stream: (&trace{}).stream("")}
		}),
	)
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newStatusSource))

	resp, err := dialServer(t, m).Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertEqual(t, healthpb.HealthCheckResponse_SERVICE_UNKNOWN, resp.GetStatus())
}

func TestSlots_ConstructorErrorFailsInitNamingTheSlot(t *testing.T) {
	t.Parallel()

	err := initError(t, grpcserver.WithSlot(grpcserver.SlotLimits, func() (grpcserver.Interceptors, error) {
		return grpcserver.Interceptors{}, oops.Errorf("no such policy")
	}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "limits")
	testza.AssertContains(t, err.Error(), "no such policy")
}

func TestReplaceSlot_ReplacesTheDefault(t *testing.T) {
	t.Parallel()

	everythingIsDataLoss := grpcserver.Interceptors{
		Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if _, err := handler(ctx, req); err != nil {
				return nil, status.Error(codes.DataLoss, "replaced")
			}
			return &healthpb.HealthCheckResponse{}, nil
		},
	}

	client := start(t, funcHealthServer{err: apperrors.NotFound("gone")},
		grpcserver.WithSlot(grpcserver.SlotErrorBoundary, grpcserver.Interceptors{}),
		grpcserver.ReplaceSlot(grpcserver.SlotErrorBoundary, everythingIsDataLoss),
	)

	testza.AssertEqual(t, codes.DataLoss, check(t, client).Code())
}

func TestReplaceSlot_WithoutValuesLeavesTheSlotEmpty(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{err: apperrors.NotFound("gone")}, grpcserver.ReplaceSlot(grpcserver.SlotErrorBoundary))

	// Nothing renders the AppError, so grpc-go reports it as Unknown.
	testza.AssertEqual(t, codes.Unknown, check(t, client).Code())
	testza.AssertEqual(t, codes.Unknown, watch(t, client).Code())
}

func TestWithRequiredSlots_FailsInitNamingTheEmptySlot(t *testing.T) {
	t.Parallel()

	err := initError(t, grpcserver.WithRequiredSlots(grpcserver.SlotAuth, grpcserver.SlotAuthz, grpcserver.SlotValidate))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth, authz")
	testza.AssertNotContains(t, err.Error(), "validate")

	err = initError(t,
		grpcserver.WithRequiredSlots(grpcserver.SlotValidate),
		grpcserver.ReplaceSlot(grpcserver.SlotValidate),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "validate")
}

func TestWithRequiredSlots_NeedsBothHalves(t *testing.T) {
	t.Parallel()

	var calls trace

	err := initError(t,
		grpcserver.WithRequiredSlots(grpcserver.SlotLimits),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.unary("unary only")),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "do not cover both unary and streaming RPCs: limits")

	// Two one-sided entries cover the slot between them.
	testza.AssertNoError(t, initError(t,
		grpcserver.WithRequiredSlots(grpcserver.SlotLimits, grpcserver.SlotAuth),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.unary("unary")),
		grpcserver.WithSlot(grpcserver.SlotLimits, calls.stream("stream")),
		grpcserver.WithSlot(grpcserver.SlotAuth, calls.pair("auth")),
	))
}

func TestSlots_OneSidedSecurityEntryFailsInit(t *testing.T) {
	t.Parallel()

	var calls trace

	err := initError(t, grpcserver.WithSlot(grpcserver.SlotAuth, calls.unary("unary only")))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "auth slot covers only unary RPCs")
	testza.AssertContains(t, err.Error(), "leave streaming RPCs unchecked")

	err = initError(t, grpcserver.WithSlot(grpcserver.SlotAuthz, grpcserver.Interceptors{Stream: calls.stream("stream only")}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "authz slot covers only streaming RPCs")

	// Elsewhere one half is enough.
	testza.AssertNoError(t, initError(t, grpcserver.WithSlot(grpcserver.SlotDeadline, calls.unary("unary only"))))
}

func TestErrorBoundary_HandlerStatusErrorKeepsItsStatus(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{err: status.Error(codes.NotFound, "no such user")})

	for _, st := range []*status.Status{check(t, client), watch(t, client)} {
		testza.AssertEqual(t, codes.NotFound, st.Code())
		testza.AssertEqual(t, "no such user", st.Message())
	}
}

func TestErrorBoundary_LimiterRejectionKeepsItsStatus(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{},
		grpcserver.WithSlot(grpcserver.SlotLimits, rejecting(codes.ResourceExhausted, "rate limit exceeded")),
	)

	for _, st := range []*status.Status{check(t, client), watch(t, client)} {
		testza.AssertEqual(t, codes.ResourceExhausted, st.Code())
		testza.AssertEqual(t, "rate limit exceeded", st.Message())
	}
}

func TestErrorBoundary_RendersAppErrorOnStreams(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{err: apperrors.PermissionDenied("nope")})

	st := watch(t, client)
	testza.AssertEqual(t, codes.PermissionDenied, st.Code())
	testza.AssertEqual(t, "nope", st.Message())
}

func TestErrorBoundary_ForeignErrorIsOpaqueInternal(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{err: errForeign})

	st := check(t, client)
	testza.AssertEqual(t, codes.Internal, st.Code())
	testza.AssertEqual(t, "internal error", st.Message())
}

func TestErrorBoundary_MapperFromDIChangesTheRendering(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(local, grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{err: errForeign}))

	// Listed after the server: the boundary's constructor declares the dependency.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(func() *apperrors.Mappers {
		return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
			if errors.Is(err, errForeign) {
				return apperrors.NotFound("no such row"), true
			}
			return nil, false
		})
	}))

	client := dialServer(t, m)
	for _, st := range []*status.Status{check(t, client), watch(t, client)} {
		testza.AssertEqual(t, codes.NotFound, st.Code())
		testza.AssertEqual(t, "no such row", st.Message())
	}
}

type panicWatchServer struct {
	healthpb.UnimplementedHealthServer
}

func (panicWatchServer) Watch(*healthpb.HealthCheckRequest, healthpb.Health_WatchServer) error {
	panic("stream boom")
}

func TestRecovery_StreamPanicIsOpaqueInternal(t *testing.T) {
	t.Parallel()

	st := watch(t, start(t, panicWatchServer{}))
	testza.AssertEqual(t, codes.Internal, st.Code())
	testza.AssertEqual(t, "internal error", st.Message())
}

// countingStats counts the RPCs a stats handler was told about.
type countingStats struct {
	mu   sync.Mutex
	rpcs int
}

func (s *countingStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rpcs++
	return ctx
}

func (*countingStats) HandleRPC(context.Context, stats.RPCStats) {}

func (*countingStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (*countingStats) HandleConn(context.Context, stats.ConnStats) {}

func (s *countingStats) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rpcs
}

func TestSlotTelemetry_HoldsStatsHandlers(t *testing.T) {
	t.Parallel()

	value, built := &countingStats{}, &countingStats{}
	client := start(t, funcHealthServer{},
		grpcserver.ReplaceSlot(grpcserver.SlotTelemetry, value),
		grpcserver.WithSlot(grpcserver.SlotTelemetry, func() (stats.Handler, error) { return built, nil }),
		grpcserver.WithRequiredSlots(grpcserver.SlotTelemetry),
	)

	testza.AssertEqual(t, codes.OK, check(t, client).Code())
	testza.AssertEqual(t, 1, value.count())
	testza.AssertEqual(t, 1, built.count())
}

func TestSlotTelemetry_CanBeEmptied(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{}, grpcserver.ReplaceSlot(grpcserver.SlotTelemetry))
	testza.AssertEqual(t, codes.OK, check(t, client).Code())

	err := initError(t, grpcserver.ReplaceSlot(grpcserver.SlotTelemetry), grpcserver.WithRequiredSlots(grpcserver.SlotTelemetry))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "telemetry")
}

func TestWithServerOptions_ReachTheServer(t *testing.T) {
	t.Parallel()

	client := start(t, funcHealthServer{}, grpcserver.WithServerOptions(grpc.MaxRecvMsgSize(1)))

	_, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{Service: "longer than one byte"})
	testza.AssertEqual(t, codes.ResourceExhausted, status.Code(err))
}

func TestWithTapHandle_RunsBeforeThePipeline(t *testing.T) {
	t.Parallel()

	var calls trace
	shed := func(source *statusSource) tap.ServerInHandle {
		return func(ctx context.Context, _ *tap.Info) (context.Context, error) {
			if source.status == healthpb.HealthCheckResponse_NOT_SERVING {
				return ctx, status.Error(codes.Unavailable, "overloaded")
			}
			return ctx, nil
		}
	}

	m := grpcserver.NewModule(local,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{}),
		grpcserver.WithSlot(grpcserver.SlotUser, calls.pair("user")),
		grpcserver.WithTapHandle(tap.ServerInHandle(func(ctx context.Context, _ *tap.Info) (context.Context, error) {
			calls.add("tap")
			return ctx, nil
		})),
		grpcserver.WithTapHandle(shed),
	)
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newStatusSource))

	st := check(t, dialServer(t, m))
	testza.AssertEqual(t, codes.Unavailable, st.Code())
	testza.AssertEqual(t, []string{"tap"}, calls.take())
}

func TestWithTapHandle_MissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(grpcserver.WithTapHandle(func(*statusSource) tap.ServerInHandle { return nil }))

	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(m).Validate(), lakta.ErrUnmetDependency))
	testza.AssertPanics(t, func() { grpcserver.WithTapHandle(42) })
}

func denyAll() grpcserver.Interceptors {
	deny := func() error {
		return status.Error(codes.Unauthenticated, "no token")
	}

	return grpcserver.Interceptors{
		Unary: func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
			return nil, deny()
		},
		Stream: func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error {
			return deny()
		},
	}
}

func TestSlots_BuiltInHealthServiceBypassesAuth(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
			c.HealthCheck = true
		},
		grpcserver.WithSlot(grpcserver.SlotAuth, denyAll()),
	)
	testkit.NewRuntimeHarness(t, m)

	// A probe carries no credentials: the module's own health service is not
	// asked for any, whatever sits in the auth slot.
	_, err := dialServer(t, m).Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
}

func TestSlots_AppRegisteredHealthServiceIsNotExempt(t *testing.T) {
	t.Parallel()

	m := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
			c.HealthCheck = false
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, okHealthServer{}),
		grpcserver.WithSlot(grpcserver.SlotAuth, denyAll()),
	)
	testkit.NewRuntimeHarness(t, m)

	// Only the built-in service is exempt; a service the app registered under
	// the same name goes through the pipeline like any other.
	_, err := dialServer(t, m).Check(context.Background(), &healthpb.HealthCheckRequest{})
	testza.AssertEqual(t, codes.Unauthenticated, status.Code(err))
}
