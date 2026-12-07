package errors_test

import (
	stderrors "errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const noteNotFoundReason = "NOTE_NOT_FOUND"

func downstreamNotFound() *errpkg.DownstreamError {
	down := errpkg.Downstream(errpkg.CodeNotFound, status.Error(codes.NotFound, "note 42 not found"))
	down.Message = "note 42 not found"
	down.Reason = noteNotFoundReason
	down.Domain = "notes"
	down.Meta = map[string]string{"note_id": "42"}

	return down
}

func TestDownstream_ReturnedUnchangedIsNotThisServicesAnswer(t *testing.T) {
	t.Parallel()

	tests := map[errpkg.Code]errpkg.Code{
		errpkg.CodeNotFound:          errpkg.CodeInternal,
		errpkg.CodePermissionDenied:  errpkg.CodeInternal,
		errpkg.CodeInternal:          errpkg.CodeInternal,
		errpkg.CodeUnavailable:       errpkg.CodeUnavailable,
		errpkg.CodeDeadlineExceeded:  errpkg.CodeUnavailable,
		errpkg.CodeResourceExhausted: errpkg.CodeUnavailable,
		errpkg.CodeAborted:           errpkg.CodeUnavailable,
	}

	for callee, want := range tests {
		// Wrapped the way application code wraps: the rule must see through it.
		err := oops.Wrapf(errpkg.Downstream(callee, stderrors.New("callee said: secret detail")), "load note")
		got := errpkg.FromError(err)

		testza.AssertEqual(t, want, got.Code, string(callee))
		testza.AssertNotContains(t, got.Message, "secret detail", string(callee))
		testza.AssertEqual(t, "", got.Reason, string(callee))
		testza.AssertErrorIs(t, got, err, string(callee))
	}
}

func TestDownstreamCode_IsHowAHandlerBranches(t *testing.T) {
	t.Parallel()

	err := oops.Wrapf(downstreamNotFound(), "load note")

	testza.AssertEqual(t, errpkg.CodeNotFound, errpkg.DownstreamCode(err))
	testza.AssertEqual(t, errpkg.Code(""), errpkg.DownstreamCode(nil))
	testza.AssertEqual(t, errpkg.Code(""), errpkg.DownstreamCode(errpkg.NotFound("own answer")))
	// The client library's error stays reachable.
	testza.AssertEqual(t, codes.NotFound, status.Code(stderrors.Unwrap(downstreamNotFound())))
}

func TestForward_MakesTheCalleesAnswerThisServicesOwn(t *testing.T) {
	t.Parallel()

	down := downstreamNotFound()
	got := errpkg.FromError(errpkg.Forward(oops.Wrapf(down, "load note")))

	testza.AssertEqual(t, errpkg.CodeNotFound, got.Code)
	testza.AssertEqual(t, "note 42 not found", got.Message)
	testza.AssertEqual(t, noteNotFoundReason, got.Reason)
	testza.AssertEqual(t, "notes", got.Domain)
	testza.AssertEqual(t, "42", got.Meta["note_id"])
	testza.AssertErrorIs(t, got, down)

	testza.AssertNil(t, errpkg.Forward(nil))

	plain := stderrors.New("boom")
	testza.AssertEqual(t, plain, errpkg.Forward(plain))
}

func TestCodeFromGRPC(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, errpkg.Code(""), errpkg.CodeFromGRPC(codes.OK))
	testza.AssertEqual(t, errpkg.CodeNotFound, errpkg.CodeFromGRPC(codes.NotFound))
	testza.AssertEqual(t, errpkg.CodeInvalidArgument, errpkg.CodeFromGRPC(codes.OutOfRange))
	testza.AssertEqual(t, errpkg.CodeCanceled, errpkg.CodeFromGRPC(codes.Canceled))
	testza.AssertEqual(t, errpkg.CodeInternal, errpkg.CodeFromGRPC(codes.DataLoss))
}

func TestCodeFromWire(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		wire       codes.Code
		reason     string
		wantCode   errpkg.Code
		wantReason string
	}{
		"no reason":                     {codes.NotFound, "", errpkg.CodeNotFound, ""},
		"reason repeats the code":       {codes.NotFound, "NOT_FOUND", errpkg.CodeNotFound, ""},
		"reason is the finer code":      {codes.InvalidArgument, "VALIDATION", errpkg.CodeValidation, ""},
		"reason of the callee's own":    {codes.NotFound, noteNotFoundReason, errpkg.CodeNotFound, noteNotFoundReason},
		"a code for a different status": {codes.NotFound, "UNAVAILABLE", errpkg.CodeNotFound, "UNAVAILABLE"},
		"an own reason on an internal":  {codes.Internal, "LEDGER_CORRUPT", errpkg.CodeInternal, "LEDGER_CORRUPT"},
	}

	for name, tt := range tests {
		code, reason := errpkg.CodeFromWire(tt.wire, tt.reason)
		testza.AssertEqual(t, tt.wantCode, code, name)
		testza.AssertEqual(t, tt.wantReason, reason, name)
	}
}

func TestCodeFromHTTP(t *testing.T) {
	t.Parallel()

	tests := map[int]errpkg.Code{
		200: "", 304: "", 400: errpkg.CodeInvalidArgument, 401: errpkg.CodeUnauthenticated, 403: errpkg.CodePermissionDenied,
		404: errpkg.CodeNotFound, 405: errpkg.CodeFailedPrecondition, 408: errpkg.CodeDeadlineExceeded, 409: errpkg.CodeAborted,
		418: errpkg.CodeInvalidArgument, 429: errpkg.CodeResourceExhausted, 499: errpkg.CodeCanceled, 500: errpkg.CodeInternal,
		501: errpkg.CodeUnimplemented, 502: errpkg.CodeUnavailable, 503: errpkg.CodeUnavailable, 504: errpkg.CodeDeadlineExceeded,
	}
	for status, want := range tests {
		testza.AssertEqual(t, want, errpkg.CodeFromHTTP(status), status)
	}
}

func TestCodeServerFault(t *testing.T) {
	t.Parallel()

	for _, code := range []errpkg.Code{errpkg.CodeInternal, errpkg.CodeUnavailable, errpkg.CodeDeadlineExceeded, errpkg.CodeUnimplemented, "MY_CUSTOM"} {
		testza.AssertTrue(t, code.ServerFault(), string(code))
	}
	for _, code := range []errpkg.Code{"", errpkg.CodeNotFound, errpkg.CodeValidation, errpkg.CodeResourceExhausted, errpkg.CodeCanceled, errpkg.CodeAborted} {
		testza.AssertFalse(t, code.ServerFault(), string(code))
	}
}
