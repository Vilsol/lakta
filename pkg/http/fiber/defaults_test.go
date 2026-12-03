package fiberserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/oklog/ulid/v2"
)

const (
	validUUID = "0192b7a4-7c1e-7d0a-9a5e-3f1c2b4d5e6f"
	validULID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

	accessLogMessage = "finished http request"
	denyHeader       = "X-Deny"
	hostKey          = "host"
	healthComponent  = "test"
	userPath         = "/users/42"
	userProcedure    = "GET /users/:id"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // test sink
}

type accessLine struct {
	Level     string `json:"level"`
	Msg       string `json:"msg"`
	Procedure string `json:"procedure"`
	Code      int    `json:"code"`
	Duration  *int64 `json:"duration_ms"`
	RequestID string `json:"request_id"`
	ErrorCode string `json:"error_code"`

	Error json.RawMessage `json:"error"`
}

// accessLines returns the access-log lines written so far, in order.
func (b *syncBuffer) accessLines(t *testing.T) []accessLine {
	t.Helper()

	return b.lines(t, accessLogMessage)
}

func (b *syncBuffer) lines(t *testing.T, msg string) []accessLine {
	t.Helper()

	b.mu.Lock()
	defer b.mu.Unlock()

	var lines []accessLine
	for raw := range strings.Lines(b.buf.String()) {
		var line accessLine
		testza.AssertNil(t, json.Unmarshal([]byte(raw), &line))
		if line.Msg == msg {
			lines = append(lines, line)
		}
	}

	return lines
}

// mentions counts the log lines written so far that contain text.
func (b *syncBuffer) mentions(text string) int {
	b.mu.Lock()
	defer b.mu.Unlock()

	count := 0
	for raw := range strings.Lines(b.buf.String()) {
		if strings.Contains(raw, text) {
			count++
		}
	}

	return count
}

// loggerModule provides a JSON logger writing into buf so tests can assert log lines.
func loggerModule(buf *syncBuffer) *testkit.MockModule {
	m := testkit.NewMockModule()
	m.OnInit = func(ctx context.Context) error {
		lakta.ProvideValue(ctx, slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		return nil
	}
	return m
}

// send makes a GET request with the given headers and returns the status, the
// response's request ID and the body.
func send(t *testing.T, m *fiberserver.Module, path string, headers map[string]string) (int, string, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+testkit.WaitForAddr(t, m).String()+path, nil)
	testza.AssertNil(t, err)
	for name, value := range headers {
		req.Header.Set(name, value)
	}

	resp, err := http.DefaultClient.Do(req)
	testza.AssertNil(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)

	return resp.StatusCode, resp.Header.Get(fiberserver.RequestIDHeader), string(body)
}

func isULID(s string) bool {
	_, err := ulid.ParseStrict(s)
	return err == nil
}

// requestIDRoute answers with the request ID the handler sees.
func requestIDRoute(app *fiber.App) {
	app.Get("/", func(c fiber.Ctx) error { return c.SendString(lakta.RequestID(c.Context())) })
}

// deadlineRoutes answers /deadline with whether the handler's context has a
// deadline, and /slow once that context is done.
func deadlineRoutes(app *fiber.App) {
	app.Get("/deadline", func(c fiber.Ctx) error {
		if _, ok := c.Context().Deadline(); ok {
			return c.SendString("bounded")
		}
		return c.SendString("unbounded")
	})
	app.Get("/slow", func(c fiber.Ctx) error {
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(30 * time.Second):
			return c.SendString("never bounded")
		}
	})
}

func TestRequestID_GeneratedKeptOrReplaced(t *testing.T) {
	t.Parallel()

	m := newServer(routes(requestIDRoute))
	testkit.NewRuntimeHarness(t, m)

	status, id, seen := send(t, m, "/", nil)
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertTrue(t, isULID(id), id)
	testza.AssertEqual(t, id, seen)

	for _, valid := range []string{validUUID, validULID} {
		_, id, seen = send(t, m, "/", map[string]string{fiberserver.RequestIDHeader: valid})
		testza.AssertEqual(t, valid, id)
		testza.AssertEqual(t, valid, seen)
	}

	// 36 characters, so it is the UUID parser that has to turn it down.
	for _, invalid := range []string{"../../etc/passwd", "not-a-uuid-but-exactly-36-chars-long"} {
		_, id, seen = send(t, m, "/", map[string]string{fiberserver.RequestIDHeader: invalid})
		testza.AssertTrue(t, isULID(id), id)
		testza.AssertEqual(t, id, seen)
	}

	_, first, _ := send(t, m, "/", nil)
	_, second, _ := send(t, m, "/", nil)
	testza.AssertNotEqual(t, first, second)
}

func TestRequestID_IsOnErrorResponses(t *testing.T) {
	t.Parallel()

	m := newServer(
		routes(func(app *fiber.App) {
			app.Get("/failing", func(fiber.Ctx) error { return apperrors.NotFound("no such user") })
			app.Get("/panicking", func(fiber.Ctx) error { panic("boom") })
		}),
		fiberserver.WithSlot(fiberserver.SlotAuth, func(c fiber.Ctx) error {
			if c.Get(denyHeader) != "" {
				return fiber.ErrUnauthorized
			}
			return c.Next()
		}),
	)
	testkit.NewRuntimeHarness(t, m)

	for path, want := range map[string]int{
		"/failing":   http.StatusNotFound,
		"/panicking": http.StatusInternalServerError,
		"/no-route":  http.StatusNotFound,
	} {
		status, id, _ := send(t, m, path, nil)
		testza.AssertEqual(t, want, status, path)
		testza.AssertTrue(t, isULID(id), path)
	}

	status, id, _ := send(t, m, "/failing", map[string]string{denyHeader: "1", fiberserver.RequestIDHeader: validUUID})
	testza.AssertEqual(t, http.StatusUnauthorized, status)
	testza.AssertEqual(t, validUUID, id)
}

func TestAccessLog_OneLinePerRequestWithRoutePatternAndFinalStatus(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	m := newServer(
		func(c *fiberserver.Config) { c.HealthPath = healthPath },
		routes(func(app *fiber.App) {
			app.Get("/users/:id", func(c fiber.Ctx) error { return c.SendStatus(http.StatusAccepted) })
			app.Get("/orders/:id", func(fiber.Ctx) error { return apperrors.NotFound("no such order") })
		}),
		fiberserver.WithSlot(fiberserver.SlotAuth, func(c fiber.Ctx) error {
			if c.Get(denyHeader) != "" {
				return fiber.ErrUnauthorized
			}
			return c.Next()
		}),
	)
	testkit.NewRuntimeHarness(t, loggerModule(logs), m, health.NewModule(func(c *health.Config) { c.ComponentName = healthComponent }))

	send(t, m, userPath, map[string]string{fiberserver.RequestIDHeader: validUUID})
	send(t, m, "/orders/7", nil)
	// Turned away before routing reached the route: still named by its pattern.
	send(t, m, userPath, map[string]string{denyHeader: "1"})
	send(t, m, "/no/such/route", nil)

	status, _, _ := send(t, m, healthPath, nil)
	testza.AssertEqual(t, http.StatusOK, status)

	lines := logs.accessLines(t)
	testza.AssertLen(t, lines, 4)

	for i, want := range []accessLine{
		{Procedure: userProcedure, Code: http.StatusAccepted},
		{Procedure: "GET /orders/:id", Code: http.StatusNotFound},
		{Procedure: userProcedure, Code: http.StatusUnauthorized},
		{Procedure: "GET /no/such/route", Code: http.StatusNotFound},
	} {
		testza.AssertEqual(t, want.Procedure, lines[i].Procedure)
		testza.AssertEqual(t, want.Code, lines[i].Code)
		testza.AssertEqual(t, "INFO", lines[i].Level)
		testza.AssertNotNil(t, lines[i].Duration)
		testza.AssertNotEqual(t, "", lines[i].RequestID)
	}

	testza.AssertEqual(t, validUUID, lines[0].RequestID)
}

func TestAccessLog_StatusComesFromWhicheverErrorHandlerRenders(t *testing.T) {
	t.Parallel()

	teapot := func(c fiber.Ctx, _ error) error { return c.SendStatus(http.StatusTeapot) }

	// Without telemetry nothing in the pipeline invokes the error handler:
	// fiber does, after the last middleware has returned.
	for name, options := range map[string][]fiberserver.Option{
		"own handler":           {fiberserver.WithErrorHandler(teapot)},
		"own handler, no otel":  {fiberserver.WithErrorHandler(teapot), fiberserver.ReplaceSlot(fiberserver.SlotTelemetry)},
		"fiber's handler":       {fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary)},
		"fiber's handler, bare": {fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary), fiberserver.ReplaceSlot(fiberserver.SlotTelemetry)},
	} {
		logs := &syncBuffer{}
		m := newServer(append(options, failingRoute(fiber.NewError(http.StatusConflict, "taken")))...)
		testkit.NewRuntimeHarness(t, loggerModule(logs), m)

		status, _, _ := send(t, m, "/", nil)

		lines := logs.accessLines(t)
		testza.AssertLen(t, lines, 1, name)
		testza.AssertEqual(t, "GET /", lines[0].Procedure, name)
		testza.AssertEqual(t, status, lines[0].Code, name)
	}
}

// The response of an internal error is opaque, so the log line is the only
// place its cause is written down.
func TestFailureLog_CarriesTheCauseAndTheRequestID(t *testing.T) {
	t.Parallel()

	for name, options := range map[string][]fiberserver.Option{
		"defaults":     nil,
		"no telemetry": {fiberserver.ReplaceSlot(fiberserver.SlotTelemetry)},
	} {
		logs := &syncBuffer{}
		m := newServer(append(options, routes(func(app *fiber.App) {
			app.Get("/broken", func(fiber.Ctx) error { return errors.New("connection refused") })
			app.Get("/missing/:id", func(fiber.Ctx) error {
				return apperrors.NotFound("no such order").WithCause(errors.New("no rows in result set"))
			})
		}))...)
		testkit.NewRuntimeHarness(t, loggerModule(logs), m)

		_, _, body := send(t, m, "/broken", map[string]string{fiberserver.RequestIDHeader: validUUID})
		testza.AssertNotContains(t, body, "connection refused", name)
		send(t, m, "/missing/7", nil)

		lines := logs.lines(t, "http request failed")
		testza.AssertLen(t, lines, 2, name)

		testza.AssertEqual(t, "ERROR", lines[0].Level, name)
		testza.AssertEqual(t, "GET /broken", lines[0].Procedure, name)
		testza.AssertEqual(t, http.StatusInternalServerError, lines[0].Code, name)
		testza.AssertEqual(t, "INTERNAL", lines[0].ErrorCode, name)
		testza.AssertContains(t, string(lines[0].Error), "connection refused", name)
		testza.AssertEqual(t, validUUID, lines[0].RequestID, name)

		testza.AssertEqual(t, "WARN", lines[1].Level, name)
		testza.AssertEqual(t, "GET /missing/:id", lines[1].Procedure, name)
		testza.AssertEqual(t, http.StatusNotFound, lines[1].Code, name)
		testza.AssertEqual(t, "NOT_FOUND", lines[1].ErrorCode, name)
		testza.AssertContains(t, string(lines[1].Error), `"cause":"no rows in result set"`, name)
	}
}

func TestDeadline_BoundsASlowHandlerWith504(t *testing.T) {
	t.Parallel()

	m := newServer(routes(deadlineRoutes), func(c *fiberserver.Config) { c.DefaultDeadline = 50 * time.Millisecond })
	testkit.NewRuntimeHarness(t, m)

	start := time.Now()
	got := call(t, m, http.MethodGet, "/slow", "")

	testza.AssertEqual(t, http.StatusGatewayTimeout, got.status)
	testza.AssertEqual(t, "DEADLINE_EXCEEDED", got.problem.Code)
	testza.AssertTrue(t, time.Since(start) < 10*time.Second)

	testza.AssertEqual(t, "bounded", call(t, m, http.MethodGet, "/deadline", "").body)
}

func TestDeadline_LoadsFromConfigAndZeroMeansNone(t *testing.T) {
	t.Parallel()

	unset := newServer(routes(deadlineRoutes))
	testkit.NewRuntimeHarness(t, unset)
	testza.AssertEqual(t, "unbounded", call(t, unset, http.MethodGet, "/deadline", "").body)

	configured := fiberserver.NewModule(routes(deadlineRoutes))
	testkit.NewSlice(t, configured).WithConfig(fiberData(map[string]any{
		hostKey:            loopbackHost,
		"port":             0,
		"default_deadline": "50ms",
	})).Start()
	testza.AssertEqual(t, http.StatusGatewayTimeout, call(t, configured, http.MethodGet, "/slow", "").status)
}

func TestReplaceSlot_RemovesEachBuiltInDefault(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	m := newServer(
		routes(requestIDRoute),
		routes(deadlineRoutes),
		func(c *fiberserver.Config) { c.DefaultDeadline = time.Minute },
		fiberserver.ReplaceSlot(fiberserver.SlotRequestID),
		fiberserver.ReplaceSlot(fiberserver.SlotAccessLog),
		fiberserver.ReplaceSlot(fiberserver.SlotDeadline),
	)
	testkit.NewRuntimeHarness(t, loggerModule(logs), m)

	status, id, seen := send(t, m, "/", map[string]string{fiberserver.RequestIDHeader: validUUID})
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, "", id)
	testza.AssertEqual(t, "", seen)

	testza.AssertEqual(t, "unbounded", call(t, m, http.MethodGet, "/deadline", "").body)
	testza.AssertLen(t, logs.accessLines(t), 0)
}

func TestReplaceSlot_SubstitutesABuiltInDefault(t *testing.T) {
	t.Parallel()

	own := func(c fiber.Ctx) error {
		c.SetContext(lakta.WithRequestID(c.Context(), uuid.NewString()))
		return c.Next()
	}

	m := newServer(routes(requestIDRoute), fiberserver.ReplaceSlot(fiberserver.SlotRequestID, own))
	testkit.NewRuntimeHarness(t, m)

	_, id, seen := send(t, m, "/", nil)
	testza.AssertEqual(t, "", id)
	testza.AssertNil(t, uuid.Validate(seen))
}
