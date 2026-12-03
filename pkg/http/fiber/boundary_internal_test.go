package fiberserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	errfiber "github.com/Vilsol/lakta/pkg/errors/fiber"
	"github.com/Vilsol/slox"
	"github.com/gofiber/fiber/v3"
	"github.com/samber/oops"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// failureLine is the "http request failed" line of one rendered error.
type failureLine struct {
	Level     string          `json:"level"`
	Msg       string          `json:"msg"`
	Procedure string          `json:"procedure"`
	Code      int             `json:"code"`
	ErrorCode string          `json:"error_code"`
	Error     json.RawMessage `json:"error"`
}

// problemBody is the problem+json members the boundary table asserts on.
type problemBody struct {
	Status        int               `json:"status"`
	Detail        string            `json:"detail"`
	Code          string            `json:"code"`
	Reason        string            `json:"reason"`
	Domain        string            `json:"domain"`
	Metadata      map[string]string `json:"metadata"`
	InvalidParams []any             `json:"invalid_params"`
}

// renderLogged sends body to a handler under the module's error boundary and
// returns the line the boundary logged together with what it rendered.
func renderLogged(t *testing.T, handler fiber.Handler, body string) (failureLine, problemBody) {
	t.Helper()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	app := fiber.New(fiber.Config{ErrorHandler: atBoundary(errfiber.ErrorHandler())})
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(slox.Into(c.Context(), logger))
		return c.Next()
	})
	app.Post("/notes/:id", handler)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/notes/7", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	testza.AssertNoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	testza.AssertNoError(t, err)

	var problem problemBody
	testza.AssertNoError(t, json.Unmarshal(raw, &problem))
	testza.AssertEqual(t, "application/problem+json", resp.Header.Get("Content-Type"))
	testza.AssertEqual(t, resp.StatusCode, problem.Status)

	var line failureLine
	testza.AssertNoError(t, json.Unmarshal(logs.Bytes(), &line))

	return line, problem
}

func downstream(code apperrors.Code) *apperrors.DownstreamError {
	down := apperrors.Downstream(code, errors.New("rpc error: note 7 not found in shard db-7"))
	down.Message = "note 7 not found"
	down.Reason = "NOTE_NOT_FOUND"
	down.Domain = "notes"

	return down
}

// The rows are the ones of the gRPC and Connect boundary tables.
func TestBoundaryAnswers(t *testing.T) {
	t.Parallel()

	const opaque = "internal error"

	notFound := apperrors.NotFound("user 42 not found").WithReason("USER_NOT_FOUND").WithDomain("users").WithMeta("tenant", "acme")
	native := fiber.NewError(fiber.StatusNotFound, "native fiber msg")

	tests := []struct {
		name    string
		err     error
		status  int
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
			status: http.StatusNotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "AppError without a reason", err: apperrors.FailedPrecondition("order already shipped"),
			status: http.StatusBadRequest, message: "order already shipped", level: slog.LevelWarn, errorCode: apperrors.CodeFailedPrecondition,
		},
		{
			name: "AppError with fields", err: apperrors.Validation("validation failed").WithField("email", "required"),
			status: http.StatusBadRequest, message: "validation failed", fields: 1, level: slog.LevelWarn, errorCode: apperrors.CodeValidation,
		},
		{
			name: "oops with a code", err: oops.In("users").Code("NOT_FOUND").Public("user 42 not found").Errorf("no row"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops", err: oops.Wrapf(errors.New("pq: connection refused 10.0.0.5"), "load user"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "plain error", err: errors.New("boom secret"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "oops wrapping an AppError", err: oops.Wrapf(notFound, "load user"),
			status: http.StatusNotFound, message: "user 42 not found", reason: "USER_NOT_FOUND", domain: "users",
			meta: map[string]string{"tenant": "acme"}, level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "native status", err: native,
			status: http.StatusNotFound, message: "native fiber msg", level: slog.LevelWarn, errorCode: apperrors.CodeNotFound,
		},
		{
			name: "native status wrapped by oops", err: oops.Wrapf(native, "lookup SECRET"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "native status wrapped by fmt", err: fmt.Errorf("lookup SECRET: %w", native),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "native status of another transport", err: status.Error(codes.NotFound, "native grpc msg"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, permanent", err: downstream(apperrors.CodeNotFound),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name: "downstream failure, transient", err: oops.Wrapf(downstream(apperrors.CodeDeadlineExceeded), "load note"),
			status: http.StatusServiceUnavailable, message: "service unavailable", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name:      "downstream failure, forwarded",
			err:       apperrors.Forward(downstream(apperrors.CodeNotFound)),
			status:    http.StatusNotFound,
			message:   "note 7 not found",
			reason:    "NOTE_NOT_FOUND",
			domain:    "notes",
			level:     slog.LevelWarn,
			errorCode: apperrors.CodeNotFound,
		},
		{
			name: "deadline", err: context.DeadlineExceeded,
			status: http.StatusGatewayTimeout, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "deadline, wrapped", err: oops.Wrapf(context.DeadlineExceeded, "query users"),
			status: http.StatusGatewayTimeout, message: "deadline exceeded", level: slog.LevelError, errorCode: apperrors.CodeDeadlineExceeded,
		},
		{
			name: "cancellation", err: fmt.Errorf("query users: %w", context.Canceled),
			status: 499, message: "canceled", level: slog.LevelWarn, errorCode: apperrors.CodeCanceled,
		},
		{
			name: "AppError caused by a deadline", err: apperrors.Unavailable("db is slow").WithCause(context.DeadlineExceeded),
			status: http.StatusServiceUnavailable, message: "db is slow", level: slog.LevelError, errorCode: apperrors.CodeUnavailable,
		},
		{
			name: "AppError with a code of its own", err: apperrors.New("MY_CUSTOM", "custom message"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
		{
			name:   "internal AppError with details",
			err:    apperrors.Internal("ledger corrupt").WithReason("LEDGER_CORRUPT").WithDomain("billing").WithMeta("shard", "db-7").WithField("f", "d"),
			status: http.StatusInternalServerError, message: opaque, level: slog.LevelError, errorCode: apperrors.CodeInternal,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			line, problem := renderLogged(t, func(fiber.Ctx) error { return tt.err }, "{}")

			testza.AssertEqual(t, tt.status, problem.Status)
			testza.AssertEqual(t, tt.message, problem.Detail)
			testza.AssertEqual(t, string(tt.errorCode), problem.Code)
			// problem+json leaves out a reason that only repeats the code.
			testza.AssertEqual(t, tt.reason, problem.Reason)
			testza.AssertEqual(t, tt.domain, problem.Domain)
			testza.AssertEqual(t, len(tt.meta), len(problem.Metadata))
			for k, v := range tt.meta {
				testza.AssertEqual(t, v, problem.Metadata[k])
			}
			testza.AssertEqual(t, tt.fields, len(problem.InvalidParams))

			testza.AssertEqual(t, "http request failed", line.Msg)
			testza.AssertEqual(t, tt.level.String(), line.Level)
			testza.AssertEqual(t, "POST /notes/:id", line.Procedure)
			testza.AssertEqual(t, tt.status, line.Code)
			testza.AssertEqual(t, string(tt.errorCode), line.ErrorCode)
		})
	}
}

func TestBoundaryUnparsableRequestIsInvalidArgument(t *testing.T) {
	t.Parallel()

	type note struct {
		Stars int `json:"stars"`
	}

	bind := func(c fiber.Ctx) error {
		var body note
		if err := c.Bind().Body(&body); err != nil {
			return oops.Wrapf(err, "read note")
		}
		return c.SendStatus(fiber.StatusNoContent)
	}

	for _, sent := range []string{`{"stars": `, `{"stars": "five"}`} {
		line, problem := renderLogged(t, bind, sent)

		testza.AssertEqual(t, http.StatusBadRequest, problem.Status)
		testza.AssertEqual(t, string(apperrors.CodeInvalidArgument), problem.Code)
		testza.AssertEqual(t, "malformed request body", problem.Detail)

		// The client's fault, so a warning; the parser's text is in the log only.
		testza.AssertEqual(t, slog.LevelWarn.String(), line.Level)
		testza.AssertEqual(t, problem.Code, line.ErrorCode)
		testza.AssertContains(t, string(line.Error), "bind")
	}
}

func TestBoundaryLogsWhatItDoesNotSend(t *testing.T) {
	t.Parallel()

	line, problem := renderLogged(t, func(fiber.Ctx) error {
		return apperrors.NotFound("user not found").WithMeta("user_id", "42").WithCause(errors.New("pgx: no rows in result set"))
	}, "{}")

	testza.AssertEqual(t, "user not found", problem.Detail)
	for _, want := range []string{`"message":"user not found"`, `"user_id":"42"`, `"cause":"pgx: no rows in result set"`} {
		testza.AssertContains(t, string(line.Error), want)
	}

	// An internal error's own message is for the log only.
	line, problem = renderLogged(t, func(fiber.Ctx) error {
		return apperrors.Internal("ledger corrupt").WithCause(errors.New("pq: connection refused 10.0.0.5"))
	}, "{}")

	testza.AssertEqual(t, "internal error", problem.Detail)
	testza.AssertContains(t, string(line.Error), `"message":"ledger corrupt"`)
	testza.AssertContains(t, string(line.Error), `"cause":"pq: connection refused 10.0.0.5"`)
}
