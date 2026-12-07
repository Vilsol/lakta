package errgrpc_test

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/samber/oops"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const procedure = "/notes.v1.Notes/Get"

// failureLine is the "grpc call failed" line of one rendered error.
type failureLine struct {
	Level     string          `json:"level"`
	Msg       string          `json:"msg"`
	Procedure string          `json:"procedure"`
	Code      string          `json:"code"`
	ErrorCode string          `json:"error_code"`
	Error     json.RawMessage `json:"error"`
}

// renderLogged runs handlerErr through the boundary and returns what it
// rendered together with the line it logged.
func renderLogged(t *testing.T, handlerErr error) (failureLine, error) {
	t.Helper()

	var logs bytes.Buffer
	ctx := slox.Into(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))

	_, err := errgrpc.UnaryServerInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: procedure},
		func(context.Context, any) (any, error) { return nil, handlerErr })

	var line failureLine
	testza.AssertNoError(t, json.Unmarshal(logs.Bytes(), &line))

	return line, err
}

func downstream(code apperrors.Code) *apperrors.DownstreamError {
	down := apperrors.Downstream(code, stderrors.New("rpc error: note 7 not found in shard db-7"))
	down.Message = "note 7 not found"
	down.Reason = "NOTE_NOT_FOUND"
	down.Domain = "notes"

	return down
}

// The rows are the ones of the fiber and Connect boundary tables.
func TestBoundaryAnswers(t *testing.T) {
	t.Parallel()

	const opaque = "internal error"

	notFound := apperrors.NotFound("user 42 not found").WithReason("USER_NOT_FOUND").WithDomain("users").WithMeta("tenant", "acme")
	native := status.Error(codes.NotFound, "native grpc msg")

	tests := []struct {
		name    string
		err     error
		code    codes.Code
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
			code: codes.NotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "AppError without a reason", err: apperrors.FailedPrecondition("order already shipped"),
			code: codes.FailedPrecondition, message: "order already shipped", level: slog.LevelWarn, errorCode: apperrors.CodeFailedPrecondition,
		},
		{
			name: "AppError with fields", err: apperrors.Validation("validation failed").WithField("email", "required"),
			code: codes.InvalidArgument, message: "validation failed", fields: 1, level: slog.LevelWarn, errorCode: apperrors.CodeValidation,
		},
		{
			name: "oops with a code", err: oops.In("users").Code("NOT_FOUND").Public("user 42 not found").Errorf("no row"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops", err: oops.Wrapf(stderrors.New("pq: connection refused 10.0.0.5"), "load user"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "plain error", err: stderrors.New("boom secret"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops wrapping an AppError", err: oops.Wrapf(notFound, "load user"),
			code: codes.NotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "native status wrapped by oops", err: oops.Wrapf(native, "lookup SECRET"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "native status wrapped by fmt", err: fmt.Errorf("lookup SECRET: %w", native),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, permanent", err: downstream(apperrors.CodeNotFound),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, transient", err: oops.Wrapf(downstream(apperrors.CodeDeadlineExceeded), "load note"),
			code: codes.Unavailable, message: "service unavailable", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name:      "downstream failure, forwarded",
			err:       apperrors.Forward(downstream(apperrors.CodeNotFound)),
			code:      codes.NotFound,
			message:   "note 7 not found",
			reason:    "NOTE_NOT_FOUND",
			domain:    "notes",
			level:     slog.LevelWarn,
			errorCode: apperrors.CodeNotFound,
		},
		{
			name: "deadline", err: context.DeadlineExceeded,
			code: codes.DeadlineExceeded, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "deadline, wrapped", err: oops.Wrapf(context.DeadlineExceeded, "query users"),
			code: codes.DeadlineExceeded, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "cancellation", err: fmt.Errorf("query users: %w", context.Canceled),
			code: codes.Canceled, message: "canceled", level: slog.LevelWarn, errorCode: apperrors.CodeCanceled,
		},
		{
			name: "AppError caused by a deadline", err: apperrors.Unavailable("db is slow").WithCause(context.DeadlineExceeded),
			code: codes.Unavailable, message: "db is slow", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name: "AppError with a code of its own", err: apperrors.New("MY_CUSTOM", "custom message"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "internal AppError with details",
			err:  apperrors.Internal("ledger corrupt").WithReason("LEDGER_CORRUPT").WithDomain("billing").WithMeta("shard", "db-7").WithField("f", "d"),
			code: codes.Internal, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			line, err := renderLogged(t, tt.err)

			st, ok := status.FromError(err)
			testza.AssertTrue(t, ok)
			testza.AssertEqual(t, tt.code, st.Code())
			testza.AssertEqual(t, tt.message, st.Message())

			info := findErrorInfo(st)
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
			testza.AssertEqual(t, tt.fields, len(findBadRequest(st).GetFieldViolations()))

			testza.AssertEqual(t, "grpc call failed", line.Msg)
			testza.AssertEqual(t, tt.level.String(), line.Level)
			testza.AssertEqual(t, procedure, line.Procedure)
			testza.AssertEqual(t, errgrpc.CodeName(tt.code), line.Code)

			testza.AssertEqual(t, string(tt.errorCode), line.ErrorCode)
		})
	}
}

func TestBoundaryPassesBareStatusThrough(t *testing.T) {
	t.Parallel()

	tests := map[codes.Code]struct {
		level     slog.Level
		errorCode apperrors.Code
	}{
		codes.NotFound:          {slog.LevelWarn, apperrors.CodeNotFound},
		codes.ResourceExhausted: {slog.LevelWarn, apperrors.CodeResourceExhausted},
		codes.Canceled:          {slog.LevelWarn, apperrors.CodeCanceled},
		codes.Unavailable:       {slog.LevelError, apperrors.CodeUnavailable},
		codes.Unknown:           {slog.LevelError, apperrors.CodeInternal},
	}

	for code, want := range tests {
		native := status.Error(code, "native grpc msg")

		line, err := renderLogged(t, native)

		// Not even ErrorInfo is added: the status is the answer as its author wrote it.
		testza.AssertEqual(t, native, err)
		testza.AssertEqual(t, want.level.String(), line.Level)
		testza.AssertEqual(t, errgrpc.CodeName(code), line.Code)
		testza.AssertEqual(t, string(want.errorCode), line.ErrorCode)
	}
}

func TestBoundaryLogsWhatItDoesNotSend(t *testing.T) {
	t.Parallel()

	line, err := renderLogged(t, apperrors.NotFound("user not found").
		WithMeta("user_id", "42").
		WithCause(stderrors.New("pgx: no rows in result set")))

	testza.AssertEqual(t, "user not found", status.Convert(err).Message())
	for _, want := range []string{`"message":"user not found"`, `"user_id":"42"`, `"cause":"pgx: no rows in result set"`} {
		testza.AssertContains(t, string(line.Error), want)
	}

	// An internal error's own message is for the log only.
	line, err = renderLogged(t, apperrors.Internal("ledger corrupt").WithCause(stderrors.New("pq: connection refused 10.0.0.5")))

	testza.AssertEqual(t, "internal error", status.Convert(err).Message())
	testza.AssertContains(t, string(line.Error), `"message":"ledger corrupt"`)
	testza.AssertContains(t, string(line.Error), `"cause":"pq: connection refused 10.0.0.5"`)
}

// The slots outside the boundary see only what it rendered; telemetry reads
// what the caller was told, and why, from the outcome.
func TestBoundaryReportsTheOutcome(t *testing.T) {
	t.Parallel()

	broken := apperrors.Internal("ledger corrupt").WithCause(stderrors.New("pq: connection refused 10.0.0.5"))

	tests := map[string]struct {
		err  error
		code apperrors.Code
	}{
		"an AppError":          {apperrors.NotFound("user 42 not found"), apperrors.CodeNotFound},
		"an internal AppError": {broken, apperrors.CodeInternal},
		"a foreign error":      {stderrors.New("boom secret"), apperrors.CodeInternal},
		"a bare status":        {status.Error(codes.ResourceExhausted, "slow down"), apperrors.CodeResourceExhausted},
		"a deadline":           {context.DeadlineExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, outcome := lakta.WithOutcome(slox.Into(t.Context(), slog.New(slog.DiscardHandler)))
			handler := func(context.Context, any) (any, error) { return nil, tt.err }

			_, _ = errgrpc.UnaryServerInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: procedure}, handler)

			testza.AssertEqual(t, string(tt.code), outcome.Code)
			// The handler's error, not the rendering: an INTERNAL answer has lost its cause.
			testza.AssertTrue(t, outcome.Err == tt.err, "the outcome carries what the handler returned") //nolint:errorlint // identity is the point
		})
	}

	ctx, outcome := lakta.WithOutcome(t.Context())
	_, err := errgrpc.UnaryServerInterceptor()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: procedure},
		func(context.Context, any) (any, error) { return struct{}{}, nil })
	testza.AssertNil(t, err)
	testza.AssertEqual(t, lakta.Outcome{}, *outcome)
}
