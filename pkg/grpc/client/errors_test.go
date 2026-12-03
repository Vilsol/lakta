package grpcclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"
)

const (
	noteMissing = "note 42 not found"
	notesDomain = "notes.example.com"
	chatMethod  = "/test.Chat/Talk"
)

// calleeServer answers every call, of any method, with what answer returns; a
// nil answer is an empty success.
type calleeServer struct {
	healthpb.UnimplementedHealthServer

	answer func(ctx context.Context) error
}

func (s *calleeServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if err := s.answer(ctx); err != nil {
		return nil, err
	}
	return &healthpb.HealthCheckResponse{}, nil
}

func (s *calleeServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	return s.answer(stream.Context())
}

func startCallee(t *testing.T, answer func(ctx context.Context) error) string {
	t.Helper()

	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	testza.AssertNil(t, err)

	// The unknown-service handler stands in for a bidirectional method.
	srv := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error { return answer(stream.Context()) }))
	healthpb.RegisterHealthServer(srv, &calleeServer{answer: answer})

	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return lis.Addr().String()
}

func answering(t *testing.T, code codes.Code, message string, details ...protoadapt.MessageV1) func(context.Context) error {
	t.Helper()

	st, err := status.New(code, message).WithDetails(details...)
	testza.AssertNil(t, err)

	return func(context.Context) error { return st.Err() }
}

// untilCallerGone answers only once the call's deadline passed or it was cancelled.
func untilCallerGone(ctx context.Context) error {
	<-ctx.Done()
	return status.FromContextError(ctx.Err()).Err() //nolint:wrapcheck // the test server answers with this status
}

func check(t *testing.T, ctx context.Context, addr string, options ...grpcclient.Option) error {
	t.Helper()

	_, err := healthClient(t, addr, options...).Check(ctx, &healthpb.HealthCheckRequest{})

	return err //nolint:wrapcheck // the test asserts on it
}

func asDownstream(t *testing.T, err error) *apperrors.DownstreamError {
	t.Helper()

	var down *apperrors.DownstreamError
	testza.AssertTrue(t, errors.As(err, &down), "a callee's failure is a DownstreamError")

	return down
}

func TestErrorMapping_CalleeAnswerArrivesAsDownstreamError(t *testing.T) {
	t.Parallel()

	addr := startCallee(t, answering(t, codes.NotFound, noteMissing,
		&errdetails.ErrorInfo{Reason: "NOTE_NOT_FOUND", Domain: notesDomain, Metadata: map[string]string{"id": "42"}},
	))
	err := check(t, t.Context(), addr)

	down := asDownstream(t, err)
	testza.AssertEqual(t, apperrors.CodeNotFound, down.Code)
	testza.AssertEqual(t, noteMissing, down.Message)
	testza.AssertEqual(t, "NOTE_NOT_FOUND", down.Reason)
	testza.AssertEqual(t, notesDomain, down.Domain)
	testza.AssertEqual(t, map[string]string{"id": "42"}, down.Meta)
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))

	testza.AssertEqual(t, codes.NotFound, status.Code(err), "grpc-go's status is still in the chain")
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.CodeOf(err), "returned unchanged it is not this service's answer")
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.CodeOf(apperrors.Forward(err)))
}

func TestErrorMapping_ReasonThatRepeatsTheCodeIsDropped(t *testing.T) {
	t.Parallel()

	addr := startCallee(t, answering(t, codes.NotFound, noteMissing, &errdetails.ErrorInfo{Reason: string(apperrors.CodeNotFound)}))
	down := asDownstream(t, check(t, t.Context(), addr))

	testza.AssertEqual(t, apperrors.CodeNotFound, down.Code)
	testza.AssertEqual(t, "", down.Reason)
}

func TestErrorMapping_ValidationSurvivesWithItsFieldViolations(t *testing.T) {
	t.Parallel()

	addr := startCallee(t, answering(t, codes.InvalidArgument, "invalid note",
		&errdetails.ErrorInfo{Reason: string(apperrors.CodeValidation)},
		&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: "title", Description: "required"}}},
	))
	down := asDownstream(t, check(t, t.Context(), addr))

	testza.AssertEqual(t, apperrors.CodeValidation, down.Code)
	testza.AssertEqual(t, "", down.Reason)
	testza.AssertEqual(t, []apperrors.FieldViolation{{Field: "title", Description: "required"}}, down.Fields)

	var forwarded *apperrors.AppError
	testza.AssertTrue(t, errors.As(apperrors.Forward(down), &forwarded))
	testza.AssertEqual(t, apperrors.CodeValidation, forwarded.Code)
	testza.AssertEqual(t, down.Fields, forwarded.Fields)
}

func TestErrorMapping_ReasonOfAnotherStatusIsNotTakenForTheCode(t *testing.T) {
	t.Parallel()

	// Not lakta's pairing of reason and status, so the status decides.
	addr := startCallee(t, answering(t, codes.Internal, "boom", &errdetails.ErrorInfo{Reason: "SOMETHING_ELSE"}))
	down := asDownstream(t, check(t, t.Context(), addr))
	testza.AssertEqual(t, apperrors.CodeInternal, down.Code)
	testza.AssertEqual(t, "SOMETHING_ELSE", down.Reason)

	addr = startCallee(t, answering(t, codes.Unavailable, "try later", &errdetails.ErrorInfo{Reason: string(apperrors.CodeNotFound)}))
	down = asDownstream(t, check(t, t.Context(), addr))
	testza.AssertEqual(t, apperrors.CodeUnavailable, down.Code)
	testza.AssertEqual(t, string(apperrors.CodeNotFound), down.Reason)
}

func TestErrorMapping_CallersOwnDeadlineIsNotADownstreamFailure(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	err := check(t, ctx, startCallee(t, untilCallerGone))

	testza.AssertTrue(t, errors.Is(err, context.DeadlineExceeded))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeDeadlineExceeded, apperrors.CodeOf(err))
	testza.AssertEqual(t, codes.DeadlineExceeded, status.Code(err))
}

func TestErrorMapping_CallersOwnCancellationIsNotADownstreamFailure(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)

	err := check(t, ctx, startCallee(t, untilCallerGone))

	testza.AssertTrue(t, errors.Is(err, context.Canceled))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeCanceled, apperrors.CodeOf(err))
}

func TestErrorMapping_MaxDeadlineExpiryIsADownstreamFailure(t *testing.T) {
	t.Parallel()

	err := check(t, t.Context(), startCallee(t, untilCallerGone), maxDeadline(50*time.Millisecond))

	testza.AssertEqual(t, apperrors.CodeDeadlineExceeded, apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err), "a callee that was too slow may answer next time")
}

func TestErrorMapping_AppErrorFromTheClientsOwnPipelinePassesThrough(t *testing.T) {
	t.Parallel()

	rejection := apperrors.Unavailable("circuit open")
	reject := func(context.Context, string, any, any, *grpc.ClientConn, grpc.UnaryInvoker, ...grpc.CallOption) error {
		return rejection
	}

	err := check(t, t.Context(), startTestGRPCServer(t), grpcclient.WithSlot(lakta.ClientSlotResilience, reject))

	testza.AssertTrue(t, errors.Is(err, rejection))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err))
}

func TestErrorMapping_ErrorThatIsNoStatusPassesThrough(t *testing.T) {
	t.Parallel()

	errNoToken := errors.New("no token")
	fail := func(context.Context, string, any, any, *grpc.ClientConn, grpc.UnaryInvoker, ...grpc.CallOption) error {
		return errNoToken
	}

	err := check(t, t.Context(), startTestGRPCServer(t), grpcclient.WithSlot(lakta.ClientSlotAuth, fail))

	testza.AssertTrue(t, errors.Is(err, errNoToken))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
}

func TestErrorMapping_ReplaceSlotRestoresTheBareStatus(t *testing.T) {
	t.Parallel()

	addr := startCallee(t, answering(t, codes.NotFound, noteMissing))
	err := check(t, t.Context(), addr, grpcclient.ReplaceSlot(lakta.ClientSlotErrorMapping))

	_, bare := err.(interface{ GRPCStatus() *status.Status })
	testza.AssertTrue(t, bare)
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
}

func TestErrorMapping_ResilienceSlotSeesTheStatus(t *testing.T) {
	t.Parallel()

	var seen []error
	retry := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		seen = append(seen, invoker(ctx, method, req, reply, cc, opts...))
		err := invoker(ctx, method, req, reply, cc, opts...)
		seen = append(seen, err)

		return err
	}

	addr := startCallee(t, answering(t, codes.Unavailable, "try later"))
	err := check(t, t.Context(), addr, grpcclient.WithSlot(lakta.ClientSlotResilience, retry))

	testza.AssertLen(t, seen, 2)
	for _, attempt := range seen {
		_, bare := attempt.(interface{ GRPCStatus() *status.Status })
		testza.AssertTrue(t, bare)
		testza.AssertEqual(t, codes.Unavailable, status.Code(attempt))
	}
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.DownstreamCode(err))
}

func TestErrorMapping_ServerStreamErrorIsMappedAndEOFIsNot(t *testing.T) {
	t.Parallel()

	failing := healthClient(t, startCallee(t, answering(t, codes.NotFound, noteMissing, &errdetails.ErrorInfo{Domain: notesDomain})))
	stream, err := failing.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	_, err = stream.Recv()
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))
	testza.AssertEqual(t, notesDomain, asDownstream(t, err).Domain)
	testza.AssertEqual(t, codes.NotFound, status.Code(err))

	ending := healthClient(t, startCallee(t, func(context.Context) error { return nil }))
	stream, err = ending.Watch(t.Context(), &healthpb.HealthCheckRequest{})
	testza.AssertNil(t, err)

	_, err = stream.Recv()
	testza.AssertTrue(t, err == io.EOF, "the end of a stream is not a failure") //nolint:errorlint // generated code compares io.EOF directly
}

// chatStream opens a bidirectional stream on a client module's connection.
func chatStream(t *testing.T, ctx context.Context, addr string) grpc.ClientStream { //nolint:ireturn // grpc's stream is an interface
	t.Helper()

	h := testkit.NewHarness(t)
	m := grpcclient.NewModule(insecureTarget(addr), grpcclient.WithClient(func(cc grpc.ClientConnInterface) grpc.ClientConnInterface { return cc }))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	stream, err := lakta.MustInvoke[grpc.ClientConnInterface](h.Ctx()).NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, chatMethod)
	testza.AssertNil(t, err)

	return stream
}

func TestErrorMapping_BidiStreamErrorIsMapped(t *testing.T) {
	t.Parallel()

	stream := chatStream(t, t.Context(), startCallee(t, answering(t, codes.FailedPrecondition, "room closed")))

	err := stream.RecvMsg(&healthpb.HealthCheckResponse{})
	testza.AssertEqual(t, apperrors.CodeFailedPrecondition, apperrors.DownstreamCode(err))
	testza.AssertEqual(t, "room closed", asDownstream(t, err).Message)
}

func TestErrorMapping_BidiStreamCancelledByTheCallerIsNotADownstreamFailure(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	stream := chatStream(t, ctx, startCallee(t, untilCallerGone))
	testza.AssertNil(t, stream.SendMsg(&healthpb.HealthCheckRequest{}))
	cancel()

	err := stream.RecvMsg(&healthpb.HealthCheckResponse{})
	testza.AssertTrue(t, errors.Is(err, context.Canceled))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
}
