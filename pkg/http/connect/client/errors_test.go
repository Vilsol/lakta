package connectclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectclient "github.com/Vilsol/lakta/pkg/http/connect/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	noteMissing = "note 42 not found"
	notesDomain = "notes.example.com"
)

func answering(t *testing.T, code connect.Code, message string, details ...proto.Message) func(context.Context) error {
	t.Helper()

	cerr := connect.NewError(code, errors.New(message))
	for _, d := range details {
		detail, err := connect.NewErrorDetail(d)
		testza.AssertNil(t, err)
		cerr.AddDetail(detail)
	}

	return func(context.Context) error { return cerr }
}

// untilCallerGone answers only once the call's deadline passed or it was cancelled.
func untilCallerGone(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err() //nolint:wrapcheck // the test server answers with the context error
}

func asDownstream(t *testing.T, err error) *apperrors.DownstreamError {
	t.Helper()

	var down *apperrors.DownstreamError
	testza.AssertTrue(t, errors.As(err, &down), "a downstream's failure is a DownstreamError")

	return down
}

func callChat(ctx context.Context, c *connectclient.Client) error {
	stream := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](c.HTTPClient(), c.BaseURL()+chatProcedure, c.Options()...).CallBidiStream(ctx)
	defer func() { _ = stream.CloseResponse() }()

	if err := stream.Send(wrapperspb.String("hi")); err != nil {
		return err //nolint:wrapcheck // tests inspect the raw error
	}
	_ = stream.CloseRequest()

	_, err := stream.Receive()

	return err //nolint:wrapcheck // tests inspect the raw error
}

func TestErrorMapping_DownstreamAnswerArrivesAsDownstreamError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = answering(t, connect.CodeNotFound, noteMissing,
		&errdetails.ErrorInfo{Reason: "NOTE_NOT_FOUND", Domain: notesDomain, Metadata: map[string]string{"id": "42"}},
	)

	c := e.client(t)
	for _, err := range []error{call(token(t), c), callStream(token(t), c), callChat(token(t), c)} {
		down := asDownstream(t, err)
		testza.AssertEqual(t, apperrors.CodeNotFound, down.Code)
		testza.AssertEqual(t, noteMissing, down.Message)
		testza.AssertEqual(t, "NOTE_NOT_FOUND", down.Reason)
		testza.AssertEqual(t, notesDomain, down.Domain)
		testza.AssertEqual(t, map[string]string{"id": "42"}, down.Meta)
		testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))

		testza.AssertEqual(t, connect.CodeNotFound, connect.CodeOf(err), "Connect's error is still in the chain")
		testza.AssertEqual(t, apperrors.CodeInternal, apperrors.CodeOf(err), "returned unchanged it is not this service's answer")
		testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.CodeOf(apperrors.Forward(err)))
	}
}

func TestErrorMapping_ReasonThatRepeatsTheCodeIsDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = answering(t, connect.CodeNotFound, noteMissing, &errdetails.ErrorInfo{Reason: string(apperrors.CodeNotFound)})

	down := asDownstream(t, call(token(t), e.client(t)))
	testza.AssertEqual(t, apperrors.CodeNotFound, down.Code)
	testza.AssertEqual(t, "", down.Reason)
}

func TestErrorMapping_ValidationSurvivesWithItsFieldViolations(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = answering(t, connect.CodeInvalidArgument, "invalid note",
		&errdetails.ErrorInfo{Reason: string(apperrors.CodeValidation)},
		&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: "title", Description: "required"}}},
	)

	down := asDownstream(t, call(token(t), e.client(t)))
	testza.AssertEqual(t, apperrors.CodeValidation, down.Code)
	testza.AssertEqual(t, "", down.Reason)
	testza.AssertEqual(t, []apperrors.FieldViolation{{Field: "title", Description: "required"}}, down.Fields)

	var forwarded *apperrors.AppError
	testza.AssertTrue(t, errors.As(apperrors.Forward(down), &forwarded))
	testza.AssertEqual(t, apperrors.CodeValidation, forwarded.Code)
	testza.AssertEqual(t, down.Fields, forwarded.Fields)
}

func TestErrorMapping_ReasonOfAnotherCodeIsNotTakenForTheCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	// Not lakta's pairing of reason and code, so the code on the wire decides.
	e.down.answer = answering(t, connect.CodeInternal, "boom", &errdetails.ErrorInfo{Reason: "SOMETHING_ELSE"})
	down := asDownstream(t, call(token(t), e.client(t)))
	testza.AssertEqual(t, apperrors.CodeInternal, down.Code)
	testza.AssertEqual(t, "SOMETHING_ELSE", down.Reason)

	e.down.answer = answering(t, connect.CodeUnavailable, "try later", &errdetails.ErrorInfo{Reason: string(apperrors.CodeNotFound)})
	down = asDownstream(t, call(token(t), e.client(t)))
	testza.AssertEqual(t, apperrors.CodeUnavailable, down.Code)
	testza.AssertEqual(t, string(apperrors.CodeNotFound), down.Reason)
}

func TestErrorMapping_CallersOwnDeadlineIsNotADownstreamFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = untilCallerGone

	c := e.client(t)
	for _, do := range []func(context.Context, *connectclient.Client) error{call, callStream, callChat} {
		ctx, cancel := context.WithTimeout(token(t), 100*time.Millisecond)
		err := do(ctx, c)
		cancel()

		testza.AssertTrue(t, errors.Is(err, context.DeadlineExceeded))
		testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
		testza.AssertEqual(t, apperrors.CodeDeadlineExceeded, apperrors.CodeOf(err))
	}
}

func TestErrorMapping_CallersOwnCancellationIsNotADownstreamFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = untilCallerGone

	ctx, cancel := context.WithCancel(token(t))
	time.AfterFunc(100*time.Millisecond, cancel)

	err := call(ctx, e.client(t))
	testza.AssertTrue(t, errors.Is(err, context.Canceled))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeCanceled, apperrors.CodeOf(err))
}

func TestErrorMapping_MaxDeadlineExpiryIsADownstreamFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.answer = untilCallerGone

	c := e.client(t, func(c *connectclient.Config) { c.MaxDeadline = 100 * time.Millisecond })
	for _, do := range []func(context.Context, *connectclient.Client) error{call, callStream} {
		err := do(token(t), c)

		testza.AssertEqual(t, apperrors.CodeDeadlineExceeded, apperrors.DownstreamCode(err))
		testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err), "a downstream that was too slow may answer next time")
	}
}

func TestErrorMapping_AppErrorFromTheClientsOwnPipelinePassesThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	rejection := apperrors.Unavailable("circuit open")
	reject := connect.UnaryInterceptorFunc(func(connect.UnaryFunc) connect.UnaryFunc {
		return func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) { return nil, rejection }
	})

	err := call(token(t), e.client(t, connectclient.WithSlot(lakta.ClientSlotResilience, reject)))
	testza.AssertTrue(t, errors.Is(err, rejection))
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestAsService_TokenEndpointFailures(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	secretFile := filepath.Join(t.TempDir(), "secret")
	testza.AssertNil(t, os.WriteFile(secretFile, []byte("s3cret"), 0o600))

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	err := call(connectclient.AsService(t.Context()), e.client(t, connectclient.WithClientCredentials(gone.URL, "tmplsvc", secretFile)))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err), "an unreachable token endpoint may be back for the next call")

	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(rejecting.Close)

	err = call(connectclient.AsService(t.Context()), e.client(t, connectclient.WithClientCredentials(rejecting.URL, "tmplsvc", secretFile)))
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.CodeOf(err), "rejected client credentials are this service's own fault")
	testza.AssertEqual(t, apperrors.Code(""), apperrors.DownstreamCode(err))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}
