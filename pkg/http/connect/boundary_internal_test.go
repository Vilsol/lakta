package connect

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const boundaryProcedure = "/notes.v1.Notes/Get"

// failureLine is the "connect call failed" line of one rendered error.
type failureLine struct {
	Level     string          `json:"level"`
	Msg       string          `json:"msg"`
	Procedure string          `json:"procedure"`
	Code      string          `json:"code"`
	ErrorCode string          `json:"error_code"`
	Error     json.RawMessage `json:"error"`
}

// renderLogged runs handlerErr through the boundary and returns the line it
// logged together with what it rendered.
func renderLogged(t *testing.T, handlerErr error) (failureLine, error) {
	t.Helper()

	var logs bytes.Buffer
	ctx := slox.Into(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))

	err := errorBoundaryInterceptor{}.render(ctx, boundaryProcedure, handlerErr)

	var line failureLine
	testza.AssertNoError(t, json.Unmarshal(logs.Bytes(), &line))

	return line, err
}

func wireDetails(t *testing.T, cerr *connect.Error) (*errdetails.ErrorInfo, *errdetails.BadRequest) {
	t.Helper()

	var (
		info *errdetails.ErrorInfo
		bad  *errdetails.BadRequest
	)
	for _, d := range cerr.Details() {
		v, err := d.Value()
		testza.AssertNoError(t, err)

		switch detail := v.(type) {
		case *errdetails.ErrorInfo:
			info = detail
		case *errdetails.BadRequest:
			bad = detail
		}
	}

	return info, bad
}

func downstream(code apperrors.Code) *apperrors.DownstreamError {
	down := apperrors.Downstream(code, stderrors.New("rpc error: note 7 not found in shard db-7"))
	down.Message = "note 7 not found"
	down.Reason = "NOTE_NOT_FOUND"
	down.Domain = "notes"

	return down
}

// The rows are the ones of the fiber and gRPC boundary tables.
func TestBoundaryAnswers(t *testing.T) {
	t.Parallel()

	const opaque = "internal error"

	notFound := apperrors.NotFound("user 42 not found").WithReason("USER_NOT_FOUND").WithDomain("users").WithMeta("tenant", "acme")
	native := connect.NewError(connect.CodeNotFound, stderrors.New("native connect msg"))

	tests := []struct {
		name    string
		err     error
		code    connect.Code
		message string
		reason  string
		domain  string
		meta    map[string]string
		fields  int

		level     slog.Level
		errorCode apperrors.Code
	}{
		{
			name: "AppError", err: notFound,
			code: connect.CodeNotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "AppError without a reason", err: apperrors.FailedPrecondition("order already shipped"),
			code: connect.CodeFailedPrecondition, message: "order already shipped",
			level: slog.LevelWarn, errorCode: apperrors.CodeFailedPrecondition,
		},
		{
			name: "AppError with fields", err: apperrors.Validation("validation failed").WithField("email", "required"),
			code: connect.CodeInvalidArgument, message: "validation failed", fields: 1, level: slog.LevelWarn, errorCode: apperrors.CodeValidation,
		},
		{
			name: "oops with a code", err: oops.In("users").Code("NOT_FOUND").Public("user 42 not found").Errorf("no row"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops", err: oops.Wrapf(stderrors.New("pq: connection refused 10.0.0.5"), "load user"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "plain error", err: stderrors.New("boom secret"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops wrapping an AppError", err: oops.Wrapf(notFound, "load user"),
			code: connect.CodeNotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "native status wrapped by oops", err: oops.Wrapf(native, "lookup SECRET"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "native status wrapped by fmt", err: fmt.Errorf("lookup SECRET: %w", native),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "native status of another transport", err: status.Error(codes.NotFound, "native grpc msg"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, permanent", err: downstream(apperrors.CodeNotFound),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, transient", err: oops.Wrapf(downstream(apperrors.CodeDeadlineExceeded), "load note"),
			code: connect.CodeUnavailable, message: "service unavailable", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name:      "downstream failure, forwarded",
			err:       apperrors.Forward(downstream(apperrors.CodeNotFound)),
			code:      connect.CodeNotFound,
			message:   "note 7 not found",
			reason:    "NOTE_NOT_FOUND",
			domain:    "notes",
			level:     slog.LevelWarn,
			errorCode: apperrors.CodeNotFound,
		},
		{
			name: "deadline", err: context.DeadlineExceeded,
			code: connect.CodeDeadlineExceeded, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "deadline, wrapped", err: oops.Wrapf(context.DeadlineExceeded, "query users"),
			code: connect.CodeDeadlineExceeded, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "cancellation", err: fmt.Errorf("query users: %w", context.Canceled),
			code: connect.CodeCanceled, message: "canceled", level: slog.LevelWarn, errorCode: apperrors.CodeCanceled,
		},
		{
			name: "AppError caused by a deadline", err: apperrors.Unavailable("db is slow").WithCause(context.DeadlineExceeded),
			code: connect.CodeUnavailable, message: "db is slow", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name: "AppError with a code of its own", err: apperrors.New("MY_CUSTOM", "custom message"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "internal AppError with details",
			err:  apperrors.Internal("ledger corrupt").WithReason("LEDGER_CORRUPT").WithDomain("billing").WithMeta("shard", "db-7").WithField("f", "d"),
			code: connect.CodeInternal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			line, err := renderLogged(t, tt.err)

			var cerr *connect.Error
			testza.AssertTrue(t, stderrors.As(err, &cerr))
			testza.AssertEqual(t, tt.code, cerr.Code())
			testza.AssertEqual(t, tt.message, cerr.Message())

			info, bad := wireDetails(t, cerr)
			testza.AssertNotNil(t, info)
			// Without a reason of its own, ErrorInfo carries the code.
			wantReason := tt.reason
			if wantReason == "" {
				wantReason = string(tt.errorCode)
			}
			testza.AssertEqual(t, wantReason, info.GetReason())
			testza.AssertEqual(t, tt.domain, info.GetDomain())
			testza.AssertEqual(t, len(tt.meta), len(info.GetMetadata()))
			for k, v := range tt.meta {
				testza.AssertEqual(t, v, info.GetMetadata()[k])
			}
			testza.AssertEqual(t, tt.fields, len(bad.GetFieldViolations()))

			testza.AssertEqual(t, "connect call failed", line.Msg)
			testza.AssertEqual(t, tt.level.String(), line.Level)
			testza.AssertEqual(t, boundaryProcedure, line.Procedure)
			testza.AssertEqual(t, tt.code.String(), line.Code)
			testza.AssertEqual(t, string(tt.errorCode), line.ErrorCode)
		})
	}
}

func TestBoundaryPassesBareConnectErrorThrough(t *testing.T) {
	t.Parallel()

	tests := map[connect.Code]struct {
		level     slog.Level
		errorCode apperrors.Code
	}{
		connect.CodeNotFound:          {slog.LevelWarn, apperrors.CodeNotFound},
		connect.CodeResourceExhausted: {slog.LevelWarn, apperrors.CodeResourceExhausted},
		connect.CodeCanceled:          {slog.LevelWarn, apperrors.CodeCanceled},
		connect.CodeUnavailable:       {slog.LevelError, apperrors.CodeUnavailable},
		connect.CodeUnknown:           {slog.LevelError, apperrors.CodeInternal},
	}

	for code, want := range tests {
		// What it wraps does not reclassify it: its author chose the code.
		native := connect.NewError(code, context.DeadlineExceeded)

		line, err := renderLogged(t, native)

		// Not even ErrorInfo is added: the error is the answer as its author wrote it.
		testza.AssertEqual(t, error(native), err)
		testza.AssertEqual(t, 0, len(native.Details()))
		testza.AssertEqual(t, want.level.String(), line.Level)
		testza.AssertEqual(t, code.String(), line.Code)
		testza.AssertEqual(t, string(want.errorCode), line.ErrorCode)
	}
}

func TestBoundaryLogsWhatItDoesNotSend(t *testing.T) {
	t.Parallel()

	line, err := renderLogged(t, apperrors.NotFound("user not found").
		WithMeta("user_id", "42").
		WithCause(stderrors.New("pgx: no rows in result set")))

	testza.AssertEqual(t, "not_found: user not found", err.Error())
	for _, want := range []string{`"message":"user not found"`, `"user_id":"42"`, `"cause":"pgx: no rows in result set"`} {
		testza.AssertContains(t, string(line.Error), want)
	}

	// An internal error's own message is for the log only.
	line, err = renderLogged(t, apperrors.Internal("ledger corrupt").WithCause(stderrors.New("pq: connection refused 10.0.0.5")))

	testza.AssertEqual(t, "internal: internal error", err.Error())
	testza.AssertContains(t, string(line.Error), `"message":"ledger corrupt"`)
	testza.AssertContains(t, string(line.Error), `"cause":"pq: connection refused 10.0.0.5"`)
}

func TestBoundary_ReportsWhatTheCallerIsToldAndWhy(t *testing.T) {
	t.Parallel()

	cause := stderrors.New("pq: connection refused")
	native := connect.NewError(connect.CodeFailedPrecondition, stderrors.New("not ready yet"))

	tests := map[string]struct {
		handlerErr error
		code       apperrors.Code
	}{
		"an AppError is its own code":                        {apperrors.NotFound("no such note"), apperrors.CodeNotFound},
		"an internal one is INTERNAL, with its cause":        {apperrors.Internal("ledger write failed").WithCause(cause), apperrors.CodeInternal},
		"an unknown error is INTERNAL":                       {cause, apperrors.CodeInternal},
		"a Connect error passed through is its Connect code": {native, apperrors.CodeFailedPrecondition},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, outcome := lakta.WithOutcome(slox.Into(t.Context(), slog.New(slog.DiscardHandler)))

			rendered := errorBoundaryInterceptor{}.render(ctx, boundaryProcedure, tt.handlerErr)
			testza.AssertNotNil(t, rendered)

			testza.AssertEqual(t, string(tt.code), outcome.Code)
			// The handler's error as it was returned, not the rendered answer.
			testza.AssertTrue(t, outcome.Err == tt.handlerErr) //nolint:errorlint // identity is the point
		})
	}
}
