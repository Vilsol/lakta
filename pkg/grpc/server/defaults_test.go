package grpcserver_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/oklog/ulid/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	finishedCall = "finished grpc call"

	checkProcedure = "/grpc.health.v1.Health/Check"
	watchProcedure = "/grpc.health.v1.Health/Watch"
)

// seenCall is what a handler observed of the pipeline's work.
type seenCall struct {
	requestID   string
	hasDeadline bool
	remaining   time.Duration
}

func observeCall(ctx context.Context) seenCall {
	deadline, ok := ctx.Deadline()
	return seenCall{requestID: lakta.RequestID(ctx), hasDeadline: ok, remaining: time.Until(deadline)}
}

// probeServer reports what its handlers see and answers with err. With wait
// set, Check blocks until its context ends and returns the context's error.
type probeServer struct {
	healthpb.UnimplementedHealthServer

	seen chan seenCall
	err  error
	wait bool
}

func newProbe() *probeServer { return &probeServer{seen: make(chan seenCall, 1)} }

func (s *probeServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	s.seen <- observeCall(ctx)

	if s.wait {
		<-ctx.Done()
		return nil, ctx.Err() //nolint:wrapcheck // the bare context error is what the boundary must map
	}

	return &healthpb.HealthCheckResponse{}, s.err
}

func (s *probeServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	s.seen <- observeCall(stream.Context())
	return s.err
}

func checkHeader(ctx context.Context, t *testing.T, client healthpb.HealthClient) (metadata.MD, *status.Status) {
	t.Helper()

	var header metadata.MD
	_, err := client.Check(ctx, &healthpb.HealthCheckRequest{}, grpc.Header(&header))

	return header, status.Convert(err)
}

// watchHeader runs a stream to its end: the handler sends nothing, so a
// successful one ends in io.EOF, which status.Convert reports as Unknown.
func watchHeader(ctx context.Context, t *testing.T, client healthpb.HealthClient) (metadata.MD, *status.Status) {
	t.Helper()

	stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	_, recvErr := stream.Recv()
	header, err := stream.Header()
	testza.AssertNil(t, err)

	return header, status.Convert(recvErr)
}

func withInboundID(ctx context.Context, id string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, grpcserver.RequestIDMetadataKey, id)
}

func isULID(s string) bool {
	_, err := ulid.ParseStrict(s)
	return err == nil
}

func setDeadlines(defaultDeadline, maxDeadline time.Duration) grpcserver.Option {
	return func(c *grpcserver.Config) {
		c.DefaultDeadline = defaultDeadline
		c.MaxDeadline = maxDeadline
	}
}

func TestRequestID_GeneratedWhenAbsent(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe)

	header, st := checkHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.OK, st.Code())
	id := (<-probe.seen).requestID
	testza.AssertTrue(t, isULID(id), "handler must see a generated ULID, got %q", id)
	testza.AssertEqual(t, []string{id}, header.Get(grpcserver.RequestIDMetadataKey))

	header, _ = watchHeader(t.Context(), t, client)
	streamID := (<-probe.seen).requestID
	testza.AssertTrue(t, isULID(streamID), "stream handler must see a generated ULID, got %q", streamID)
	testza.AssertNotEqual(t, id, streamID)
	testza.AssertEqual(t, []string{streamID}, header.Get(grpcserver.RequestIDMetadataKey))
}

func TestRequestID_ValidInboundIsKept(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe)

	for _, id := range []string{"0195f2c4-7a3e-7c1b-9d2f-3b6a5e4d2c10", "01ARZ3NDEKTSV4RRFFQ69G5FAV"} {
		ctx := withInboundID(t.Context(), id)

		header, st := checkHeader(ctx, t, client)
		testza.AssertEqual(t, codes.OK, st.Code())
		testza.AssertEqual(t, id, (<-probe.seen).requestID)
		testza.AssertEqual(t, []string{id}, header.Get(grpcserver.RequestIDMetadataKey))

		header, _ = watchHeader(ctx, t, client)
		testza.AssertEqual(t, id, (<-probe.seen).requestID)
		testza.AssertEqual(t, []string{id}, header.Get(grpcserver.RequestIDMetadataKey))
	}
}

func TestRequestID_InvalidInboundIsReplaced(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe)

	for _, inbound := range []string{"abc", `x" level="error`, "0195f2c4-7a3e-7c1b-9d2f-3b6a5e4d2c1", ""} {
		ctx := withInboundID(t.Context(), inbound)

		header, _ := checkHeader(ctx, t, client)
		id := (<-probe.seen).requestID
		testza.AssertTrue(t, isULID(id), "handler must see a generated ULID for inbound %q, got %q", inbound, id)
		testza.AssertEqual(t, []string{id}, header.Get(grpcserver.RequestIDMetadataKey))

		header, _ = watchHeader(ctx, t, client)
		id = (<-probe.seen).requestID
		testza.AssertTrue(t, isULID(id), "stream handler must see a generated ULID for inbound %q, got %q", inbound, id)
		testza.AssertEqual(t, []string{id}, header.Get(grpcserver.RequestIDMetadataKey))
	}
}

func TestRequestID_ReturnedWhenTheCallFails(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	probe.err = apperrors.NotFound("gone")
	client := start(t, probe)

	header, st := checkHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.NotFound, st.Code())
	testza.AssertEqual(t, []string{(<-probe.seen).requestID}, header.Get(grpcserver.RequestIDMetadataKey))

	header, st = watchHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.NotFound, st.Code())
	testza.AssertEqual(t, []string{(<-probe.seen).requestID}, header.Get(grpcserver.RequestIDMetadataKey))
}

func TestRequestID_ReturnedWhenAnInnerSlotRejects(t *testing.T) {
	t.Parallel()

	client := start(t, newProbe(), grpcserver.WithSlot(grpcserver.SlotAuth, denyAll()))

	header, st := checkHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.Unauthenticated, st.Code())
	testza.AssertLen(t, header.Get(grpcserver.RequestIDMetadataKey), 1)

	header, st = watchHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.Unauthenticated, st.Code())
	testza.AssertLen(t, header.Get(grpcserver.RequestIDMetadataKey), 1)
}

func TestRequestID_EmptyReplaceSlotRemovesIt(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe, grpcserver.ReplaceSlot(grpcserver.SlotRequestID))
	ctx := withInboundID(t.Context(), "01ARZ3NDEKTSV4RRFFQ69G5FAV")

	header, _ := checkHeader(ctx, t, client)
	testza.AssertEqual(t, "", (<-probe.seen).requestID)
	testza.AssertLen(t, header.Get(grpcserver.RequestIDMetadataKey), 0)

	header, _ = watchHeader(ctx, t, client)
	testza.AssertEqual(t, "", (<-probe.seen).requestID)
	testza.AssertLen(t, header.Get(grpcserver.RequestIDMetadataKey), 0)
}

func TestDeadline_ZeroLeavesCallsAlone(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe)

	_, st := checkHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.OK, st.Code())
	testza.AssertFalse(t, (<-probe.seen).hasDeadline)

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	checkHeader(ctx, t, client)
	seen := <-probe.seen
	testza.AssertTrue(t, seen.hasDeadline)
	testza.AssertTrue(t, seen.remaining > 50*time.Minute)
}

func TestDeadline_DefaultAppliesToUnaryCallsWithoutOne(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe, setDeadlines(time.Minute, 0))

	checkHeader(t.Context(), t, client)
	seen := <-probe.seen
	testza.AssertTrue(t, seen.hasDeadline)
	testza.AssertTrue(t, seen.remaining <= time.Minute)
	testza.AssertTrue(t, seen.remaining > 50*time.Second)

	// The default is not a cap: a client that asks for longer gets it.
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	checkHeader(ctx, t, client)
	testza.AssertTrue(t, (<-probe.seen).remaining > 50*time.Minute)
}

func TestDeadline_MaxCapsUnaryClientDeadlines(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe, setDeadlines(0, time.Minute))

	long, cancelLong := context.WithTimeout(t.Context(), time.Hour)
	defer cancelLong()

	checkHeader(long, t, client)
	seen := <-probe.seen
	testza.AssertTrue(t, seen.hasDeadline)
	testza.AssertTrue(t, seen.remaining <= time.Minute)
	testza.AssertTrue(t, seen.remaining > 50*time.Second)

	short, cancelShort := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelShort()

	checkHeader(short, t, client)
	testza.AssertTrue(t, (<-probe.seen).remaining <= 10*time.Second)

	// The cap alone gives a call without a deadline none.
	checkHeader(t.Context(), t, client)
	testza.AssertFalse(t, (<-probe.seen).hasDeadline)
}

func TestDeadline_StreamsAreLeftAlone(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe, setDeadlines(time.Minute, time.Minute))

	watchHeader(t.Context(), t, client)
	testza.AssertFalse(t, (<-probe.seen).hasDeadline)

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	watchHeader(ctx, t, client)
	testza.AssertTrue(t, (<-probe.seen).remaining > 50*time.Minute)
}

func TestDeadline_ExceededReachesTheClientAsDeadlineExceeded(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	probe.wait = true
	client := start(t, probe, setDeadlines(50*time.Millisecond, 0))

	// The client set no deadline, so only the server's default can end the call.
	_, st := checkHeader(t.Context(), t, client)
	testza.AssertEqual(t, codes.DeadlineExceeded, st.Code())
}

func TestDeadline_EmptyReplaceSlotRemovesIt(t *testing.T) {
	t.Parallel()

	probe := newProbe()
	client := start(t, probe, setDeadlines(time.Minute, time.Minute), grpcserver.ReplaceSlot(grpcserver.SlotDeadline))

	checkHeader(t.Context(), t, client)
	testza.AssertFalse(t, (<-probe.seen).hasDeadline)
}

func TestDeadline_BuiltInHealthServiceIsExempt(t *testing.T) {
	t.Parallel()

	reached := make(chan bool, 1)
	sawDeadline := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		_, ok := ctx.Deadline()
		reached <- ok
		return handler(ctx, req)
	}

	m := grpcserver.NewModule(local, setDeadlines(time.Minute, 0),
		func(c *grpcserver.Config) { c.HealthCheck = true },
		grpcserver.WithUnaryInterceptor(grpc.UnaryServerInterceptor(sawDeadline)),
	)
	testkit.NewRuntimeHarness(t, m)

	_, err := dialServer(t, m).Check(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)
	testza.AssertFalse(t, <-reached)
}

// logSink is a goroutine-safe log sink.
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p) //nolint:wrapcheck // test sink
}

// finished returns the access log lines written so far.
func (s *logSink) finished(t *testing.T) []map[string]any {
	t.Helper()

	return s.lines(t, finishedCall)
}

// lines returns the lines with the given message written so far.
func (s *logSink) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	var lines []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(s.buf.String()))
	for scanner.Scan() {
		var line map[string]any
		testza.AssertNil(t, json.Unmarshal(scanner.Bytes(), &line))
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}

	return lines
}

// startLogged is start with a JSON logger the test can read back.
func startLogged(t *testing.T, options ...grpcserver.Option) (healthpb.HealthClient, *logSink) { //nolint:ireturn // grpc client is inherently an interface
	t.Helper()

	sink := &logSink{}
	logger := testkit.NewMockModule()
	logger.OnInit = func(ctx context.Context) error {
		lakta.ProvideValue(ctx, slog.New(slog.NewJSONHandler(sink, nil)))
		return nil
	}

	m := grpcserver.NewModule(append([]grpcserver.Option{local}, options...)...)
	testkit.NewRuntimeHarness(t, logger, m)

	return dialServer(t, m), sink
}

func TestAccessLog_LogsProcedureCodeDurationAndRequestID(t *testing.T) {
	t.Parallel()

	client, sink := startLogged(t, grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{}))

	header, _ := checkHeader(t.Context(), t, client)
	lines := sink.finished(t)
	testza.AssertLen(t, lines, 1)
	testza.AssertEqual(t, checkProcedure, lines[0]["procedure"])
	testza.AssertEqual(t, "ok", lines[0]["code"])
	testza.AssertEqual(t, "INFO", lines[0]["level"])
	testza.AssertEqual(t, header.Get(grpcserver.RequestIDMetadataKey)[0], lines[0]["request_id"])
	_, hasDuration := lines[0]["duration_ms"].(float64)
	testza.AssertTrue(t, hasDuration, "duration_ms must be a number")

	watchHeader(t.Context(), t, client)
	lines = sink.finished(t)
	testza.AssertLen(t, lines, 2)
	testza.AssertEqual(t, watchProcedure, lines[1]["procedure"])
	testza.AssertEqual(t, "ok", lines[1]["code"])
}

func TestAccessLog_LogsTheRenderedCode(t *testing.T) {
	t.Parallel()

	client, sink := startLogged(t,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{err: apperrors.NotFound("gone")}),
	)

	testza.AssertEqual(t, codes.NotFound, check(t, client).Code())
	testza.AssertEqual(t, codes.NotFound, watch(t, client).Code())

	lines := sink.finished(t)
	testza.AssertLen(t, lines, 2)
	testza.AssertEqual(t, "not_found", lines[0]["code"])
	testza.AssertEqual(t, "not_found", lines[1]["code"])
}

func TestAccessLog_SkipsTheBuiltInHealthService(t *testing.T) {
	t.Parallel()

	client, sink := startLogged(t, func(c *grpcserver.Config) { c.HealthCheck = true })

	testza.AssertEqual(t, codes.OK, check(t, client).Code())
	testza.AssertEqual(t, codes.Unimplemented, watch(t, client).Code())
	testza.AssertLen(t, sink.finished(t), 0)
}

func TestAccessLog_EmptyReplaceSlotRemovesIt(t *testing.T) {
	t.Parallel()

	client, sink := startLogged(t,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{}),
		grpcserver.ReplaceSlot(grpcserver.SlotAccessLog),
	)

	testza.AssertEqual(t, codes.OK, check(t, client).Code())
	testza.AssertLen(t, sink.finished(t), 0)
}

// panickingHealthServer panics with value on either kind of RPC.
type panickingHealthServer struct {
	healthpb.UnimplementedHealthServer

	value any
}

func (s panickingHealthServer) Check(context.Context, *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	panic(s.value)
}

func (s panickingHealthServer) Watch(*healthpb.HealthCheckRequest, healthpb.Health_WatchServer) error {
	panic(s.value)
}

func TestRecovery_PanicIsOpaqueInternalAndLoggedOnce(t *testing.T) {
	t.Parallel()

	// A panic is a crash whatever its value: an AppError in it is not the answer.
	for _, value := range []any{"secret-panic-value", apperrors.NotFound("secret-panic-value")} {
		client, sink := startLogged(t, grpcserver.WithService(&healthpb.Health_ServiceDesc, panickingHealthServer{value: value}))

		for _, st := range []*status.Status{check(t, client), watch(t, client)} {
			testza.AssertEqual(t, codes.Internal, st.Code())
			testza.AssertEqual(t, "internal error", st.Message())
		}

		// The boundary's line is the only one about the panic, and it has the value and the stack.
		testza.AssertLen(t, sink.lines(t, "recovered from panic in grpc handler"), 0)

		failed := sink.lines(t, "grpc call failed")
		testza.AssertLen(t, failed, 2)
		for _, line := range failed {
			testza.AssertEqual(t, "ERROR", line["level"])
			testza.AssertEqual(t, "internal", line["code"])
			testza.AssertEqual(t, "INTERNAL", line["error_code"])

			logged := fmt.Sprint(line["error"])
			testza.AssertContains(t, logged, "panic in grpc handler: secret-panic-value")
			testza.AssertContains(t, logged, "panickingHealthServer")
		}
	}
}
