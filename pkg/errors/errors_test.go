package errors_test

import (
	"bytes"
	"context"
	stderrors "errors"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
	"google.golang.org/grpc/codes"
)

func TestConstructorsSeedStatuses(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  *errpkg.AppError
		code errpkg.Code
		http int
		grpc codes.Code
	}{
		{"NotFound", errpkg.NotFound("m"), errpkg.CodeNotFound, 404, codes.NotFound},
		{"InvalidArgument", errpkg.InvalidArgument("m"), errpkg.CodeInvalidArgument, 400, codes.InvalidArgument},
		{"Validation", errpkg.Validation("m"), errpkg.CodeValidation, 400, codes.InvalidArgument},
		{"Unauthenticated", errpkg.Unauthenticated("m"), errpkg.CodeUnauthenticated, 401, codes.Unauthenticated},
		{"PermissionDenied", errpkg.PermissionDenied("m"), errpkg.CodePermissionDenied, 403, codes.PermissionDenied},
		{"AlreadyExists", errpkg.AlreadyExists("m"), errpkg.CodeAlreadyExists, 409, codes.AlreadyExists},
		{"FailedPrecondition", errpkg.FailedPrecondition("m"), errpkg.CodeFailedPrecondition, 400, codes.FailedPrecondition},
		{"Unavailable", errpkg.Unavailable("m"), errpkg.CodeUnavailable, 503, codes.Unavailable},
		{"Internal", errpkg.Internal("m"), errpkg.CodeInternal, 500, codes.Internal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testza.AssertEqual(t, tc.code, tc.err.Code)
			testza.AssertEqual(t, tc.http, tc.err.HTTP)
			testza.AssertEqual(t, tc.grpc, tc.err.GRPC)
			testza.AssertEqual(t, "m", tc.err.Message)
			testza.AssertEqual(t, "m", tc.err.Error())
		})
	}
}

func TestNewUnknownCodeDefaultsInternal(t *testing.T) {
	t.Parallel()

	err := errpkg.New("SOMETHING_ELSE", "boom")
	testza.AssertEqual(t, 500, err.HTTP)
	testza.AssertEqual(t, codes.Internal, err.GRPC)
}

func TestBuildersChainWithoutMutatingInputs(t *testing.T) {
	t.Parallel()

	cause := stderrors.New("root cause")
	base := errpkg.InvalidArgument("bad")

	enriched := base.WithField("user.email", "required").WithMeta("k", "v").WithCause(cause)

	testza.AssertEqual(t, 1, len(enriched.Fields))
	testza.AssertEqual(t, "user.email", enriched.Fields[0].Field)
	testza.AssertEqual(t, "required", enriched.Fields[0].Description)
	testza.AssertEqual(t, "v", enriched.Meta["k"])
	testza.AssertErrorIs(t, enriched, cause)
	testza.AssertEqual(t, cause, enriched.Unwrap())

	// Builders copy, so a shared package-level error is never written to.
	testza.AssertEqual(t, 0, len(base.Fields))
	testza.AssertEqual(t, 0, len(base.Meta))
	testza.AssertNil(t, base.Unwrap())

	withReason := enriched.WithReason("EMAIL_REQUIRED").WithDomain("users")
	testza.AssertEqual(t, "EMAIL_REQUIRED", withReason.ReasonOrCode())
	testza.AssertEqual(t, "users", withReason.Domain)
	testza.AssertEqual(t, "INVALID_ARGUMENT", enriched.ReasonOrCode())
}

func TestFromErrorNil(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, errpkg.FromError(nil))
}

func TestFromErrorAppErrorPassthrough(t *testing.T) {
	t.Parallel()

	orig := errpkg.NotFound("gone").WithMeta("k", "v")
	got := errpkg.FromError(orig)

	testza.AssertEqual(t, orig, got)
	testza.AssertEqual(t, errpkg.CodeNotFound, got.Code)
}

func TestFromErrorAppErrorWrapped(t *testing.T) {
	t.Parallel()

	orig := errpkg.NotFound("gone")
	wrapped := oops.Wrapf(orig, "context")
	got := errpkg.FromError(wrapped)

	testza.AssertEqual(t, errpkg.CodeNotFound, got.Code)
}

// An oops error is an internal failure whatever it carries: only an AppError
// says what the caller is told.
func TestFromErrorOopsIsAlwaysInternal(t *testing.T) {
	t.Parallel()

	for name, oopsErr := range map[string]error{
		"plain":            oops.Errorf("nope"),
		"canonical code":   oops.Code("NOT_FOUND").Public("note not found").Errorf("lookup 42"),
		"custom code":      oops.In("note").Code("NOTE_NOT_FOUND").With("email", "jane@example.com").Errorf("lookup failed"),
		"wrapping a plain": oops.Wrapf(stderrors.New("pq: connection refused"), "load note"),
	} {
		got := errpkg.FromError(oopsErr)

		testza.AssertEqual(t, errpkg.CodeInternal, got.Code, name)
		testza.AssertEqual(t, "internal error", got.Message, name)
		testza.AssertEqual(t, "", got.Reason, name)
		testza.AssertEqual(t, 0, len(got.Meta), name)
		testza.AssertErrorIs(t, got, oopsErr, name)
	}

	// Wrapping an AppError for the log keeps it the answer.
	got := errpkg.FromError(oops.With("note_id", 42).Wrapf(errpkg.NotFound("note not found"), "load note"))
	testza.AssertEqual(t, errpkg.CodeNotFound, got.Code)
}

func TestFromErrorContext(t *testing.T) {
	t.Parallel()

	deadline := errpkg.FromError(oops.Wrapf(context.DeadlineExceeded, "query"))
	testza.AssertEqual(t, errpkg.CodeDeadlineExceeded, deadline.Code)
	testza.AssertEqual(t, 504, deadline.HTTP)

	canceled := errpkg.FromError(context.Canceled)
	testza.AssertEqual(t, errpkg.CodeCanceled, canceled.Code)
	testza.AssertEqual(t, 499, canceled.HTTP)
	testza.AssertEqual(t, codes.Canceled, canceled.GRPC)

	// The author's own answer is not overridden by what caused it.
	own := errpkg.FromError(errpkg.Unavailable("db is slow").WithCause(context.DeadlineExceeded))
	testza.AssertEqual(t, errpkg.CodeUnavailable, own.Code)
}

func TestNewCodesMapToTransportStatus(t *testing.T) {
	t.Parallel()

	tests := map[errpkg.Code]struct {
		http int
		grpc codes.Code
	}{
		errpkg.CodeDeadlineExceeded:  {504, codes.DeadlineExceeded},
		errpkg.CodeResourceExhausted: {429, codes.ResourceExhausted},
		errpkg.CodeUnimplemented:     {501, codes.Unimplemented},
		errpkg.CodeAborted:           {409, codes.Aborted},
		errpkg.CodeCanceled:          {499, codes.Canceled},
	}
	for code, want := range tests {
		got := errpkg.New(code, "x")
		testza.AssertEqual(t, want.http, got.HTTP, string(code))
		testza.AssertEqual(t, want.grpc, got.GRPC, string(code))
	}
}

func TestFromErrorPlainInternal(t *testing.T) {
	t.Parallel()

	plain := stderrors.New("boom")
	got := errpkg.FromError(plain)

	testza.AssertEqual(t, errpkg.CodeInternal, got.Code)
	testza.AssertEqual(t, "internal error", got.Message)
	testza.AssertEqual(t, 500, got.HTTP)
	testza.AssertEqual(t, codes.Internal, got.GRPC)
	testza.AssertErrorIs(t, got, plain)
	testza.AssertEqual(t, plain, got.Unwrap())
}

func TestCodeOf(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, errpkg.Code(""), errpkg.CodeOf(nil))
	testza.AssertEqual(t, errpkg.CodeNotFound, errpkg.CodeOf(oops.Wrapf(errpkg.NotFound("x"), "load")))
	testza.AssertEqual(t, errpkg.CodeInternal, errpkg.CodeOf(stderrors.New("boom")))
}

func TestWireMakesInternalErrorsOpaque(t *testing.T) {
	t.Parallel()

	visible := errpkg.NotFound("note not found").WithReason("NOTE_NOT_FOUND").WithMeta("note_id", "42")
	testza.AssertEqual(t, visible, visible.Wire())

	for name, internal := range map[string]*errpkg.AppError{
		"internal":           errpkg.Internal("shard db-7 is down").WithReason("LEDGER_CORRUPT").WithDomain("billing").WithMeta("shard", "db-7").WithField("f", "d"),
		"non-canonical code": errpkg.New("MY_CUSTOM", "custom message"),
	} {
		wire := internal.Wire()

		testza.AssertEqual(t, errpkg.CodeInternal, wire.Code, name)
		testza.AssertEqual(t, "internal error", wire.Message, name)
		testza.AssertEqual(t, "INTERNAL", wire.ReasonOrCode(), name)
		testza.AssertEqual(t, "", wire.Domain, name)
		testza.AssertEqual(t, 0, len(wire.Meta), name)
		testza.AssertEqual(t, 0, len(wire.Fields), name)
	}
}

func TestAppErrorLogsWhatItDoesNotSend(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	var err error = errpkg.NotFound("user not found").
		WithReason("USER_NOT_FOUND").
		WithMeta("user_id", "42").
		WithCause(stderrors.New("pgx: no rows in result set"))
	logger.Error("call failed", slog.Any("error", err))

	for _, want := range []string{
		`"message":"user not found"`, `"code":"NOT_FOUND"`, `"reason":"USER_NOT_FOUND"`,
		`"user_id":"42"`, `"cause":"pgx: no rows in result set"`,
	} {
		testza.AssertContains(t, logs.String(), want)
	}
}

func TestAppErrorIsMatchesCodeAndReason(t *testing.T) {
	t.Parallel()

	errNoteNotFound := errpkg.NotFound("note not found").WithReason("NOTE_NOT_FOUND")

	returned := oops.Wrapf(errNoteNotFound.WithCause(stderrors.New("no rows")).WithMeta("note_id", "42"), "load note")
	testza.AssertTrue(t, stderrors.Is(returned, errNoteNotFound))

	testza.AssertFalse(t, stderrors.Is(errpkg.NotFound("user not found").WithReason("USER_NOT_FOUND"), errNoteNotFound))
	testza.AssertFalse(t, stderrors.Is(errpkg.NotFound("something else"), errNoteNotFound))
	testza.AssertFalse(t, stderrors.Is(stderrors.New("no rows"), errNoteNotFound))
}
