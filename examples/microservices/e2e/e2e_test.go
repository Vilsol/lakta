//go:build integration

// Package e2e_test boots the three example services as real processes against
// a real Postgres and a Temporal dev server, and checks what only the composed
// system can show: one request ID across HTTP, gRPC and a workflow activity,
// the error model on the wire, the access and failure logs, one set of metrics
// for every transport, strict config and graceful shutdown, including a
// service stopped under load behind a load balancer.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

const (
	// The Postgres the integration job provides; the test creates its own
	// database on it so it shares nothing with the other integration tests.
	postgresDSN = "postgres://test:test@localhost:5432/" //nolint:gosec // the throwaway test database CI provides
	adminDB     = "test"
	dsnOptions  = "?sslmode=disable"

	loopback = "127.0.0.1"

	svcAPI          = "api"
	svcData         = "data"
	svcOrchestrator = "orchestrator"

	readyTimeout    = time.Minute
	workflowTimeout = 30 * time.Second
	logTimeout      = 10 * time.Second
	requestTimeout  = 30 * time.Second
	probeTimeout    = time.Second
	pollInterval    = 50 * time.Millisecond
	// The runtime's own graceful-shutdown budget: a service that needs longer
	// than this to stop was not shut down gracefully.
	shutdownTimeout = 30 * time.Second
	failFastTimeout = 20 * time.Second

	envPrefix         = "LAKTA_"
	envGRPCServerPort = "LAKTA_MODULES__GRPC__SERVER__DEFAULT__PORT"
	envFiberPort      = "LAKTA_MODULES__HTTP__FIBER__DEFAULT__PORT"
	// Each service names its management instance after itself.
	envManagement = "LAKTA_MODULES__HTTP__MANAGEMENT__"
	envDrainDelay = "LAKTA_MODULES__CONFIG__CONFIG__DEFAULT__DRAIN_DELAY"

	pathHealth = "/health"
	pathReady  = "/ready"

	// The load balancer the drain cases put in front of an api instance.
	probeInterval = 100 * time.Millisecond
	drainDelay    = time.Second
	// Longer than the drain delay: a request sent just before the signal is
	// still running when the listener closes.
	slowWork     = 2 * drainDelay
	fastWorkers  = 8
	slowWorkers  = 2
	loadPause    = 5 * time.Millisecond
	loadWarmup   = 500 * time.Millisecond
	minimumLoad  = 50
	dialInterval = 10 * time.Millisecond

	requestIDHeader = "X-Request-Id"
	problemJSON     = "application/problem+json"

	pathRestaurants = "/restaurants"
	pathOrders      = "/orders"

	// Seed rows from db_data.sql.
	seedCustomer   = "c0000004-0000-0000-0000-000000000004"
	seedRestaurant = "22222222-2222-2222-2222-222222222222"
	seedMenuItem   = "b3333333-3333-3333-3333-333333333333"
	// On the menu of another restaurant.
	foreignMenuItem = "a1111111-1111-1111-1111-111111111111"

	seedRestaurants     = 4
	seedMenuItemCents   = 650
	orderQuantity       = 2
	orderSubtotalCents  = orderQuantity * seedMenuItemCents
	orderDeliveryCents  = 500
	orderTaxCents       = orderSubtotalCents / 10
	orderTotalCents     = orderSubtotalCents + orderDeliveryCents + orderTaxCents
	workflowTransitions = 3

	msgFinishedHTTP = "finished http request"
	msgFailedHTTP   = "http request failed"
	msgFinishedGRPC = "finished grpc call"
	msgActivity     = "updating order status"

	codeNotFound   = "NOT_FOUND"
	codeValidation = "VALIDATION"

	// The series every lakta service has, whatever it speaks.
	metricServer = "lakta_server_request_duration_seconds"
	metricClient = "lakta_client_request_duration_seconds"
	metricTask   = "lakta_task_duration_seconds"

	labelFiber    = `lakta_transport="fiber"`
	labelGRPC     = `lakta_transport="grpc"`
	labelOK       = `lakta_code="OK"`
	labelToData   = `lakta_instance="data"`
	labelActivity = `lakta_task_kind="activity"`

	openMetrics = "application/openmetrics-text; version=1.0.0"

	levelWarn  = " WRN "
	levelError = " ERR "
)

// logBuffer collects a process's stdout and stderr while the test reads it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p) //nolint:wrapcheck // bytes.Buffer.Write never fails
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// linesWith returns the log lines that contain every one of parts.
func (b *logBuffer) linesWith(parts ...string) []string {
	var matched []string

	for line := range strings.SplitSeq(b.String(), "\n") {
		if containsAll(line, parts...) {
			matched = append(matched, line)
		}
	}

	return matched
}

func containsAll(s string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}

	return true
}

type process struct {
	name    string
	cmd     *exec.Cmd
	logs    *logBuffer
	exited  chan struct{}
	waitErr error
	stopped sync.Once
}

// stop asks the process to shut down the way an orchestrator would and holds
// it to a clean exit inside the runtime's shutdown budget.
func (p *process) stop(t *testing.T) {
	t.Helper()

	p.stopped.Do(func() {
		select {
		case <-p.exited:
			t.Errorf("%s exited before it was asked to: %v", p.name, p.waitErr)
			return
		default:
		}

		testza.AssertNoError(t, p.cmd.Process.Signal(syscall.SIGTERM))

		select {
		case <-p.exited:
			testza.AssertNoError(t, p.waitErr, "%s must exit 0 after SIGTERM", p.name)
		case <-time.After(shutdownTimeout):
			_ = p.cmd.Process.Kill()
			<-p.exited
			t.Errorf("%s did not exit within %s of SIGTERM", p.name, shutdownTimeout)
		}
	})
}

// awaitLines waits for want log lines containing every one of parts and fails
// when there are more. The process writes its log through a pipe, so a line
// can trail the response it belongs to.
func (p *process) awaitLines(t *testing.T, want int, parts ...string) []string {
	t.Helper()

	var lines []string

	eventually(t, logTimeout, strconv.Itoa(want)+" "+p.name+" log line(s) with "+strings.Join(parts, ", "), func() bool {
		lines = p.logs.linesWith(parts...)
		return len(lines) >= want
	})

	testza.AssertLen(t, lines, want, "%s log lines with %v", p.name, parts)

	return lines
}

// awaitLine is awaitLines for a line that must be logged exactly once.
func (p *process) awaitLine(t *testing.T, parts ...string) string {
	t.Helper()

	return p.awaitLines(t, 1, parts...)[0]
}

type stack struct {
	root   string
	binDir string
	env    []string
	http   *http.Client

	temporal *testsuite.DevServer

	apiURL           string
	dataAddr         string
	orchestratorAddr string

	// Each service's management server, where /metrics is.
	management map[string]string

	api, data, orchestrator *process
}

type reply struct {
	status      int
	contentType string
	requestID   string
	body        []byte
}

type invalidParam struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// problem lists every field the example's errors may carry. Decoding is strict,
// so a response with anything else in it (metadata, a cause, a stack) fails.
type problem struct {
	Type          string         `json:"type"`
	Title         string         `json:"title"`
	Status        int            `json:"status"`
	Detail        string         `json:"detail"`
	Code          string         `json:"code"`
	Reason        string         `json:"reason"`
	InvalidParams []invalidParam `json:"invalid_params"`
}

type orderRequest struct {
	CustomerID      string             `json:"customer_id"`
	RestaurantID    string             `json:"restaurant_id"`
	DeliveryAddress string             `json:"delivery_address"`
	Items           []orderRequestItem `json:"items"`
}

type orderRequestItem struct {
	MenuItemID string `json:"menu_item_id"`
	Quantity   int32  `json:"quantity"`
}

type orderReply struct {
	Order *v1.Order `json:"order"`
}

//nolint:paralleltest // the cases share three processes and run in order: the last one stops the data service
func TestMicroservices(t *testing.T) {
	requireIntegration(t)

	s := newStack(t)

	t.Run("happy path", s.happyPath)
	t.Run("metrics", s.metrics)
	t.Run("one request ID end to end", s.requestIDEndToEnd)
	t.Run("generated request ID", s.generatedRequestID)
	t.Run("errors", s.errorResponses)
	t.Run("access and failure logs", s.accessAndFailureLogs)
	t.Run("an activity's NOT_FOUND is not retried", s.activityNotFound)
	t.Run("a draining service loses no request", s.drainUnderLoad)
	t.Run("without a drain delay requests are lost", s.stopWithoutDrainDelay)
	t.Run("a downstream failure is not forwarded", s.downstreamFailure)
}

func TestConfigStrictness(t *testing.T) {
	t.Parallel()
	requireIntegration(t)

	root := moduleRoot(t)
	binDir := buildServices(t, root, svcAPI)

	ctx, cancel := context.WithTimeout(t.Context(), failFastTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, filepath.Join(binDir, svcAPI)) //nolint:gosec // runs the binary this test just built
	cmd.Dir = root
	cmd.Env = append(
		baseEnv(),
		envFiberPort+"="+strconv.Itoa(freePorts(t, 1)[0]),
		// "prot" for "port": a key the fiber module does not have.
		"LAKTA_MODULES__HTTP__FIBER__DEFAULT__PROT=8080",
	)

	out, err := cmd.CombinedOutput()
	t.Logf("api output:\n%s", out)

	testza.AssertNoError(t, ctx.Err(), "a service with an unknown config key must fail fast, not start")

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("the service must exit on its own with a failure status, got %v", err)
	}

	testza.AssertEqual(t, 1, exitErr.ExitCode())
	testza.AssertContains(t, string(out), "modules.http.fiber.default.prot")
}

// A collector that is not there must neither hold a stopping service for its
// whole shutdown window nor turn a clean stop into a failed exit.
func TestShutdownWithoutACollector(t *testing.T) {
	t.Parallel()
	requireIntegration(t)

	const flushBound = 10 * time.Second

	root := moduleRoot(t)
	binDir := buildServices(t, root, svcAPI)
	url := "http://127.0.0.1:" + strconv.Itoa(freePorts(t, 1)[0])

	logs := &logBuffer{}
	cmd := exec.CommandContext(t.Context(), filepath.Join(binDir, svcAPI)) //nolint:gosec // runs the binary this test just built
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = logs, logs
	cmd.Env = append(
		baseEnv(),
		envFiberPort+"="+url[strings.LastIndex(url, ":")+1:],
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__EXPORTERS__TRACES=otlp",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__ENDPOINT=127.0.0.1:1",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__INSECURE=true",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__SHUTDOWN_TIMEOUT=300ms",
	)
	testza.AssertNoError(t, cmd.Start())

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	// Any answer will do: it means the service is up and has a span to flush.
	eventually(t, readyTimeout, "api to answer", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), probeTimeout)
		defer cancel()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+pathRestaurants, nil)
		if err != nil {
			return false
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}

		return resp.Body.Close() == nil
	})

	testza.AssertNoError(t, cmd.Process.Signal(syscall.SIGTERM))

	select {
	case err := <-exited:
		testza.AssertNoError(t, err, "api must exit 0 although its telemetry could not be delivered:\n%s", logs)
	case <-time.After(flushBound):
		_ = cmd.Process.Kill()
		t.Fatalf("api did not exit within %s of SIGTERM:\n%s", flushBound, logs)
	}

	testza.AssertContains(t, logs.String(), "failed to flush telemetry on shutdown")
}

func (s *stack) happyPath(t *testing.T) {
	var restaurants struct {
		Restaurants []*v1.Restaurant `json:"restaurants"`
	}

	s.call(t, http.MethodGet, pathRestaurants, "", "").decodeOK(t, &restaurants)
	testza.AssertLen(t, restaurants.Restaurants, seedRestaurants)

	var menu struct {
		Items []*v1.MenuItem `json:"items"`
	}

	s.call(t, http.MethodGet, pathRestaurants+"/"+seedRestaurant+"/menu", "", "").decodeOK(t, &menu)

	prices := make(map[string]int64, len(menu.Items))
	for _, item := range menu.Items {
		prices[item.GetId()] = item.GetPriceCents()
	}

	testza.AssertEqual(t, int64(seedMenuItemCents), prices[seedMenuItem])

	var created orderReply

	s.call(t, http.MethodPost, pathOrders, orderBody(t, seedMenuItem), "").decodeOK(t, &created)
	testza.AssertEqual(t, v1.OrderStatus_ORDER_STATUS_PLACED, created.Order.GetStatus())
	testza.AssertEqual(t, seedCustomer, created.Order.GetCustomerId())
	testza.AssertEqual(t, int64(orderSubtotalCents), created.Order.GetSubtotalCents())
	testza.AssertEqual(t, int64(orderTotalCents), created.Order.GetTotalCents())

	// The workflow walks the order through CONFIRMED and PREPARING to READY.
	order := s.awaitOrderReady(t, created.Order.GetId())
	testza.AssertEqual(t, int64(orderTotalCents), order.GetTotalCents())
	testza.AssertEqual(t, int64(orderDeliveryCents), order.GetDeliveryFeeCents())
	testza.AssertEqual(t, int64(orderTaxCents), order.GetTaxCents())
}

// metrics reads what the happy path left on each service's /metrics: the same
// series on the HTTP server, the gRPC servers, the gRPC clients between them
// and the workflow activity, told apart by labels only.
func (s *stack) metrics(t *testing.T) {
	// The api service: its routes as patterns, and its calls to both callees.
	s.awaitSeries(t, svcAPI, metricServer+"_count", labelFiber, `lakta_procedure="GET /restaurants"`, labelOK, `lakta_instance="default"`)
	s.awaitSeries(t, svcAPI, metricServer+"_count", labelFiber, `lakta_procedure="GET /restaurants/:id/menu"`, labelOK)
	s.awaitSeries(t, svcAPI, metricServer+"_count", labelFiber, `lakta_procedure="POST /orders"`, labelOK)
	s.awaitSeries(t, svcAPI, metricClient+"_count", labelGRPC, `lakta_procedure="/example.v1.DataService/ListRestaurants"`, labelOK, labelToData)
	s.awaitSeries(t, svcAPI, metricClient+"_count", labelGRPC, `lakta_procedure="/example.v1.DataService/CreateOrder"`, labelOK, labelToData)
	s.awaitSeries(
		t, svcAPI, metricClient+"_count",
		labelGRPC, `lakta_procedure="/example.v1.WorkflowService/StartOrderWorkflow"`, labelOK, `lakta_instance="orchestrator"`,
	)

	// The data service: the server side of the same calls.
	s.awaitSeries(t, svcData, metricServer+"_count", labelGRPC, `lakta_procedure="/example.v1.DataService/ListRestaurants"`, labelOK)
	s.awaitSeries(t, svcData, metricServer+"_count", labelGRPC, `lakta_procedure="/example.v1.DataService/CreateOrder"`, labelOK)
	s.awaitSeries(t, svcData, metricServer+"_count", labelGRPC, `lakta_procedure="/example.v1.DataService/UpdateOrderStatus"`, labelOK)

	// The orchestrator: a server, a client of the data service, and the activity.
	s.awaitSeries(t, svcOrchestrator, metricServer+"_count", labelGRPC, `lakta_procedure="/example.v1.WorkflowService/StartOrderWorkflow"`, labelOK)
	s.awaitSeries(
		t, svcOrchestrator, metricClient+"_count",
		labelGRPC, `lakta_procedure="/example.v1.DataService/UpdateOrderStatus"`, labelOK, labelToData,
	)
	s.awaitSeries(t, svcOrchestrator, metricTask+"_count", labelActivity, `lakta_procedure="UpdateOrderStatus"`, labelOK)

	// Readiness probes hit both kinds of server many times and are not measured.
	testza.AssertLen(t, seriesWith(s.scrape(t, svcAPI, ""), metricServer+"_count", "/health"), 0)
	testza.AssertLen(t, seriesWith(s.scrape(t, svcData, ""), metricServer+"_count", "grpc.health"), 0)

	// A scraper that asks for OpenMetrics also gets, on a latency bucket, the
	// trace of a request that landed in it.
	exemplars := seriesWith(s.scrape(t, svcAPI, openMetrics), metricServer+"_bucket", labelFiber, `# {`, `trace_id="`)
	testza.AssertTrue(t, len(exemplars) > 0, "no exemplar on the api service's latency buckets")
}

func (s *stack) requestIDEndToEnd(t *testing.T) {
	id := uuid.NewString()
	attr := requestIDAttr(id)

	var created orderReply

	resp := s.call(t, http.MethodPost, pathOrders, orderBody(t, seedMenuItem), id)
	resp.decodeOK(t, &created)
	testza.AssertEqual(t, id, resp.requestID)

	s.awaitOrderReady(t, created.Order.GetId())

	// HTTP -> gRPC: the handler's calls to both services.
	s.api.awaitLine(t, msgFinishedHTTP, attr, `procedure="POST /orders"`)
	s.data.awaitLine(t, msgFinishedGRPC, attr, "procedure=/example.v1.DataService/CreateOrder")
	s.orchestrator.awaitLine(t, msgFinishedGRPC, attr, "procedure=/example.v1.WorkflowService/StartOrderWorkflow")

	// gRPC -> Temporal header -> activity: every activity run of this order's
	// workflow logs with the ID of the HTTP request that placed the order.
	for _, line := range s.orchestrator.awaitLines(t, workflowTransitions, msgActivity, "order_id="+created.Order.GetId()) {
		testza.AssertContains(t, line, attr)
	}

	// Activity -> gRPC: the calls the activities made.
	s.data.awaitLines(t, workflowTransitions, msgFinishedGRPC, attr, "procedure=/example.v1.DataService/UpdateOrderStatus")
}

func (s *stack) generatedRequestID(t *testing.T) {
	first := s.call(t, http.MethodGet, pathRestaurants, "", "")
	second := s.call(t, http.MethodGet, pathRestaurants, "", "")

	testza.AssertEqual(t, http.StatusOK, first.status)
	testza.AssertNotEqual(t, "", first.requestID)
	testza.AssertNotEqual(t, first.requestID, second.requestID)

	s.api.awaitLine(t, msgFinishedHTTP, requestIDAttr(first.requestID), `procedure="GET /restaurants"`)
	// The ID is forwarded like one the caller sent.
	s.data.awaitLine(t, msgFinishedGRPC, requestIDAttr(first.requestID), "procedure=/example.v1.DataService/ListRestaurants")

	// A header that is no UUID or ULID is not trusted into the logs.
	const forged = "not-an-id request_id=forged"

	replaced := s.call(t, http.MethodGet, pathRestaurants, "", forged)
	testza.AssertNotEqual(t, "", replaced.requestID)
	testza.AssertNotEqual(t, forged, replaced.requestID)
	s.api.awaitLine(t, msgFinishedHTTP, requestIDAttr(replaced.requestID))
	testza.AssertLen(t, s.api.logs.linesWith("forged"), 0)
}

func (s *stack) errorResponses(t *testing.T) {
	missing := uuid.NewString()

	p := s.call(t, http.MethodGet, pathRestaurants+"/"+missing, "", "").problem(t, http.StatusNotFound)
	testza.AssertEqual(t, problem{
		Type:   "urn:lakta:error:NOT_FOUND",
		Title:  "Not Found",
		Status: http.StatusNotFound,
		Detail: "restaurant not found",
		Code:   codeNotFound,
		Reason: "RESTAURANT_NOT_FOUND",
	}, p)

	p = s.call(t, http.MethodGet, pathOrders+"/"+missing, "", "").problem(t, http.StatusNotFound)
	testza.AssertEqual(t, codeNotFound, p.Code)
	testza.AssertEqual(t, "ORDER_NOT_FOUND", p.Reason)
	testza.AssertEqual(t, "order not found", p.Detail)

	// A route nothing registered is the router's own 404, in the same shape.
	p = s.call(t, http.MethodGet, "/nothing-here", "", "").problem(t, http.StatusNotFound)
	testza.AssertEqual(t, codeNotFound, p.Code)

	p = s.call(t, http.MethodPost, pathOrders, orderBody(t, foreignMenuItem), "").problem(t, http.StatusBadRequest)
	testza.AssertEqual(t, codeValidation, p.Code)
	testza.AssertEqual(t, []invalidParam{{Name: "items[0].menu_item_id", Reason: "not on the menu"}}, p.InvalidParams)

	// A customer that does not exist is the client's mistake, though only the database can tell.
	p = s.call(t, http.MethodPost, pathOrders, orderBodyFor(t, missing, seedMenuItem), "").problem(t, http.StatusBadRequest)
	testza.AssertEqual(t, "INVALID_ARGUMENT", p.Code)
	testza.AssertEqual(t, "unknown customer or restaurant", p.Detail)

	p = s.call(t, http.MethodPost, pathOrders, `{"customer_id": `, "").problem(t, http.StatusBadRequest)
	testza.AssertEqual(t, "INVALID_ARGUMENT", p.Code)

	// Bad client input must never surface as Postgres's 22P02 turned into a 500.
	for _, path := range []string{
		pathRestaurants + "/not-a-uuid",
		pathRestaurants + "/not-a-uuid/menu",
		pathOrders + "/not-a-uuid",
		"/customers/not-a-uuid/orders",
	} {
		p = s.call(t, http.MethodGet, path, "", "").problem(t, http.StatusBadRequest)
		testza.AssertEqual(t, codeValidation, p.Code, path)
		testza.AssertEqual(t, []invalidParam{{Name: "id", Reason: "uuid"}}, p.InvalidParams, path)
	}

	p = s.call(t, http.MethodPost, pathOrders, orderBody(t, "not-a-uuid"), "").problem(t, http.StatusBadRequest)
	testza.AssertEqual(t, codeValidation, p.Code)
	testza.AssertEqual(t, []invalidParam{{Name: "items[0].menu_item_id", Reason: "uuid"}}, p.InvalidParams)
}

func (s *stack) accessAndFailureLogs(t *testing.T) {
	// The procedure is the route pattern, never the path with the ID in it.
	const procedure = `procedure="GET /restaurants/:id"`

	ok := s.call(t, http.MethodGet, pathRestaurants+"/"+seedRestaurant, "", "")
	testza.AssertEqual(t, http.StatusOK, ok.status)

	s.api.awaitLine(t, msgFinishedHTTP, requestIDAttr(ok.requestID), procedure, "code=200")
	testza.AssertLen(t, s.api.logs.linesWith(msgFailedHTTP, requestIDAttr(ok.requestID)), 0)

	failed := s.call(t, http.MethodGet, pathRestaurants+"/"+uuid.NewString(), "", "")
	testza.AssertEqual(t, http.StatusNotFound, failed.status)

	s.api.awaitLine(t, msgFinishedHTTP, requestIDAttr(failed.requestID), procedure, "code=404")

	failure := s.api.awaitLine(t, msgFailedHTTP, requestIDAttr(failed.requestID))
	testza.AssertContains(t, failure, levelWarn)
	testza.AssertContains(t, failure, procedure)
	testza.AssertContains(t, failure, "code=404")
	testza.AssertContains(t, failure, "error_code="+codeNotFound)
	// What the response left out: the callee's answer.
	testza.AssertContains(t, failure, "downstream_code="+codeNotFound)

	// Readiness probes hit both servers many times and are not in the access log.
	testza.AssertLen(t, s.api.logs.linesWith(msgFinishedHTTP, "/health"), 0)
	testza.AssertLen(t, s.data.logs.linesWith(msgFinishedGRPC, "grpc.health"), 0)

	// The data service logs its side of the same request once, as a client error.
	dataFailure := s.data.awaitLine(t, "grpc call failed", requestIDAttr(failed.requestID))
	testza.AssertContains(t, dataFailure, levelWarn)
	testza.AssertContains(t, dataFailure, "error_code="+codeNotFound)
}

// activityNotFound starts the workflow for an order that does not exist, the
// way the api service would: the data service's NOT_FOUND becomes the
// activity's own, and that code ends the workflow without another attempt.
func (s *stack) activityNotFound(t *testing.T) {
	orderID, id := uuid.NewString(), uuid.NewString()

	conn, err := grpc.NewClient(s.orchestratorAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc client: %v", err)
	}

	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(metadata.AppendToOutgoingContext(t.Context(), requestIDHeader, id), workflowTimeout)
	defer cancel()

	_, err = v1.NewWorkflowServiceClient(conn).StartOrderWorkflow(ctx, &v1.StartOrderWorkflowRequest{OrderId: orderID})
	testza.AssertNoError(t, err)

	err = s.temporal.Client().GetWorkflow(ctx, "order-sequence-workflow-"+orderID, "").Get(ctx, nil)

	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("the workflow must fail with the activity's application error, got %v", err)
	}

	testza.AssertEqual(t, codeNotFound, appErr.Type())
	testza.AssertTrue(t, appErr.NonRetryable())

	// One attempt, logged with the ID of the call that started the workflow.
	attempt := s.orchestrator.awaitLine(t, msgActivity, "order_id="+orderID)
	testza.AssertContains(t, attempt, requestIDAttr(id))
}

func (s *stack) downstreamFailure(t *testing.T) {
	s.data.stop(t)

	resp := s.call(t, http.MethodGet, pathRestaurants, "", "")
	p := resp.problem(t, http.StatusServiceUnavailable)
	testza.AssertEqual(t, "UNAVAILABLE", p.Code)
	testza.AssertEqual(t, http.StatusServiceUnavailable, p.Status)
	testza.AssertEqual(t, "", p.Reason)
	assertNoInternals(t, resp.body, s.dataAddr, "dial", "connection", "refused")

	failure := s.api.awaitLine(t, msgFailedHTTP, requestIDAttr(resp.requestID))
	testza.AssertContains(t, failure, levelError)
	testza.AssertContains(t, failure, `procedure="GET /restaurants"`)
	testza.AssertContains(t, failure, "code=503")
	testza.AssertContains(t, failure, "error_code=UNAVAILABLE")
	// The cause the caller was not told: the failed call and the client's own error.
	testza.AssertContains(t, failure, "downstream call failed: rpc error: code = Unavailable")

	s.api.awaitLine(t, msgFinishedHTTP, requestIDAttr(resp.requestID), "code=503")
}

// routed is one request the balancer sent to its backend.
type routed struct {
	path   string
	sent   time.Time
	done   time.Time
	status int
	body   string
	err    error
}

func (r routed) failed() bool {
	return r.err != nil || r.status != http.StatusOK
}

// balancer stands in for a load balancer in front of one api instance: it
// probes the readiness endpoint every probeInterval, takes the backend out of
// rotation at the first answer that is not a 200, and routes requests to it
// only while it is in rotation.
type balancer struct {
	client *http.Client
	// Health checks go over connections of their own, one per check.
	prober *http.Client
	pool   *http.Transport
	base   string

	inRotation atomic.Bool
	// Receives after every probe, so a test can act right after one.
	probed chan struct{}

	mu       sync.Mutex
	requests []routed
	// The probe that took the backend out of rotation.
	removal routed
}

func newBalancer(t *testing.T, base string) *balancer {
	t.Helper()

	// Its own connection pool, kept alive between requests as a proxy's is.
	pool := &http.Transport{MaxIdleConnsPerHost: fastWorkers + slowWorkers}
	t.Cleanup(pool.CloseIdleConnections)

	b := &balancer{
		client: &http.Client{Timeout: requestTimeout, Transport: pool},
		prober: &http.Client{Timeout: probeTimeout, Transport: &http.Transport{DisableKeepAlives: true}},
		pool:   pool,
		base:   base,
		probed: make(chan struct{}, 1),
	}
	b.inRotation.Store(true)

	return b
}

func get(ctx context.Context, client *http.Client, url string) routed {
	r := routed{path: url, sent: time.Now()}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		r.err = err
		return r
	}

	resp, err := client.Do(req)
	if err != nil {
		r.done, r.err = time.Now(), err
		return r
	}

	defer func() { _ = resp.Body.Close() }()

	var buf bytes.Buffer
	_, r.err = buf.ReadFrom(resp.Body)
	r.done, r.status, r.body = time.Now(), resp.StatusCode, buf.String()

	return r
}

// probe checks readiness until the backend leaves rotation.
func (b *balancer) probe(ctx context.Context) {
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		answer := get(ctx, b.prober, b.base+pathHealth)

		if answer.failed() {
			b.mu.Lock()
			b.removal = answer
			b.mu.Unlock()
			b.inRotation.Store(false)

			// A balancer drops its idle connections to a backend it removed.
			// One that was opened and never used would otherwise hold the
			// service's shutdown until the server's read timeout: fasthttp
			// counts a connection as active from the moment it is accepted.
			b.pool.CloseIdleConnections()

			return
		}

		select {
		case b.probed <- struct{}{}:
		default:
		}
	}
}

// route sends one request to the backend if it is in rotation, and says
// whether it did.
func (b *balancer) route(ctx context.Context, path string) (routed, bool) {
	if !b.inRotation.Load() {
		return routed{}, false
	}

	r := get(ctx, b.client, b.base+path)

	b.mu.Lock()
	b.requests = append(b.requests, r)
	b.mu.Unlock()

	return r, true
}

// load keeps workers requesting path for as long as the backend is in rotation.
func (b *balancer) load(ctx context.Context, wg *sync.WaitGroup, workers int, path string) {
	for range workers {
		wg.Go(func() {
			for ctx.Err() == nil {
				if _, ok := b.route(ctx, path); !ok {
					return
				}

				time.Sleep(loadPause)
			}
		})
	}
}

// stopped is what stopping an api instance under load looked like from outside.
type stopped struct {
	requests []routed
	// A slow request that was running when the signal was sent.
	inflight routed
	// The probe that took the instance out of rotation.
	removal routed
	// The management server's answers right after that.
	ready, live routed

	// When SIGTERM was sent, when the service port stopped accepting, when the process was gone.
	signalled, closed, exited time.Time
	exitErr                   error
	logs                      *logBuffer
}

func (r stopped) failures() []routed {
	var failed []routed

	for _, request := range r.requests {
		if request.failed() {
			failed = append(failed, request)
		}
	}

	return failed
}

// stopUnderLoad starts one more api instance with the given drain delay, puts
// a balancer and steady load in front of it, and sends it SIGTERM.
func (s *stack) stopUnderLoad(t *testing.T, delay time.Duration) stopped {
	t.Helper()

	// One for the service, one for its management server.
	ports := freePorts(t, 2)
	addr := net.JoinHostPort(loopback, strconv.Itoa(ports[0]))
	base := "http://" + addr
	management := "http://" + net.JoinHostPort(loopback, strconv.Itoa(ports[1]))
	slowPath := pathRestaurants + "?delay=" + slowWork.String()

	p := s.start(
		t, svcAPI,
		envFiberPort+"="+strconv.Itoa(ports[0]),
		envManagement+strings.ToUpper(svcAPI)+"__PORT="+strconv.Itoa(ports[1]),
		envDrainDelay+"="+delay.String(),
	)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("==== %s under load ====\n%s", p.name, p.logs.String())
		}
	})

	awaitHTTPHealth(t, p, s.http, base)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var wg sync.WaitGroup

	b := newBalancer(t, base)
	wg.Go(func() { b.probe(ctx) })
	b.load(ctx, &wg, fastWorkers, pathRestaurants)
	b.load(ctx, &wg, slowWorkers, slowPath)

	time.Sleep(loadWarmup)

	run := stopped{logs: p.logs}

	inflight := make(chan routed, 1)
	go func() {
		r, _ := b.route(ctx, slowPath)
		inflight <- r
	}()

	// Signal right after a probe, so the balancer needs a whole interval to
	// notice: the window in which it still routes to a stopping instance.
	// The first receive may be a probe from a while ago.
	for range 2 {
		select {
		case <-b.probed:
		case <-time.After(requestTimeout):
			t.Fatal("the balancer stopped probing before the instance was told to stop")
		}
	}

	closed := make(chan time.Time, 1)
	go func() {
		dialer := net.Dialer{Timeout: probeTimeout}

		for ctx.Err() == nil {
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err != nil {
				closed <- time.Now()
				return
			}

			_ = conn.Close()

			time.Sleep(dialInterval)
		}
	}()

	p.stopped.Do(func() {
		run.signalled = time.Now()
		testza.AssertNoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
	})

	eventually(t, requestTimeout, "the balancer to take the instance out of rotation", func() bool { return !b.inRotation.Load() })
	run.ready = get(ctx, s.http, management+pathReady)
	run.live = get(ctx, s.http, management+pathHealth)

	select {
	case <-p.exited:
		run.exited, run.exitErr = time.Now(), p.waitErr
	case <-time.After(delay + shutdownTimeout):
		_ = p.cmd.Process.Kill()
		<-p.exited
		t.Fatalf("api did not exit within %s of SIGTERM", delay+shutdownTimeout)
	}

	run.closed = <-closed
	run.inflight = <-inflight

	wg.Wait()

	b.mu.Lock()
	run.requests, run.removal = b.requests, b.removal
	b.mu.Unlock()

	t.Logf(
		"drain delay %s: %d requests routed, %d failed; left rotation %s after SIGTERM, listener closed after %s, exit after %s",
		delay, len(run.requests), len(run.failures()),
		run.removal.done.Sub(run.signalled).Round(time.Millisecond),
		run.closed.Sub(run.signalled).Round(time.Millisecond),
		run.exited.Sub(run.signalled).Round(time.Millisecond),
	)

	return run
}

// drainUnderLoad is a rolling restart seen from the callers' side: the service
// reports not ready, keeps serving while the balancer catches up, and only
// then stops accepting. No request routed to it fails, and one still running
// when the listener closes gets its answer.
func (s *stack) drainUnderLoad(t *testing.T) {
	run := s.stopUnderLoad(t, drainDelay)

	testza.AssertNoError(t, run.exitErr, "the api must exit 0 after SIGTERM")

	testza.AssertTrue(t, len(run.requests) >= minimumLoad, "only %d requests were routed", len(run.requests))
	for _, failed := range run.failures() {
		t.Errorf("request %s sent %s after SIGTERM failed: status %d, error %v, body %s",
			failed.path, failed.sent.Sub(run.signalled), failed.status, failed.err, failed.body)
	}

	// The instance said so itself, before its listener was gone.
	testza.AssertNoError(t, run.removal.err, "readiness must be answered, not refused")
	testza.AssertEqual(t, http.StatusServiceUnavailable, run.removal.status)
	testza.AssertContains(t, run.removal.body, `"lifecycle":"draining`)
	testza.AssertTrue(t, run.removal.done.Before(run.closed), "the listener closed before readiness turned not ready")
	testza.AssertTrue(t, run.closed.Sub(run.signalled) >= drainDelay,
		"the listener closed %s after SIGTERM, before the drain delay passed", run.closed.Sub(run.signalled))

	// The management server: not ready with the same reason, alive throughout.
	testza.AssertEqual(t, http.StatusServiceUnavailable, run.ready.status)
	testza.AssertContains(t, run.ready.body, `"lifecycle":"draining`)
	testza.AssertEqual(t, http.StatusOK, run.live.status)

	testza.AssertTrue(t, run.inflight.sent.Before(run.signalled))
	testza.AssertTrue(t, run.inflight.done.After(run.closed), "the slow request was not in flight when the listener closed")
	testza.AssertNoError(t, run.inflight.err)
	testza.AssertEqual(t, http.StatusOK, run.inflight.status, run.inflight.body)

	took := run.exited.Sub(run.signalled)
	testza.AssertTrue(t, took >= drainDelay, "shutdown took %s, less than the drain delay", took)
	testza.AssertTrue(t, took < drainDelay+shutdownTimeout, "shutdown took %s", took)

	testza.AssertLen(t, run.logs.linesWith("shutdown signal received", "drain_delay="+drainDelay.String()), 1)
}

// stopWithoutDrainDelay is the same restart with the delay configured away,
// under the production profile: the listener closes while the balancer still
// routes to it, and those requests fail. It is what the delay is for. A
// request already in flight still completes: that does not depend on the delay.
func (s *stack) stopWithoutDrainDelay(t *testing.T) {
	run := s.stopUnderLoad(t, 0)

	testza.AssertNoError(t, run.exitErr, "the api must exit 0 after SIGTERM")
	testza.AssertTrue(t, len(run.failures()) > 0, "no request failed although the listener closed while the instance was in rotation")

	testza.AssertNoError(t, run.inflight.err)
	testza.AssertEqual(t, http.StatusOK, run.inflight.status, run.inflight.body)
}

func requireIntegration(t *testing.T) {
	t.Helper()

	if os.Getenv("LAKTA_INTEGRATION") == "" {
		t.Skip("integration test skipped: set LAKTA_INTEGRATION=1 to run")
	}
}

func newStack(t *testing.T) *stack {
	t.Helper()

	// Outlives the test's own context, which is cancelled before cleanups run.
	ctx := context.WithoutCancel(t.Context())

	devServer, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{
		CachedDownload: testsuite.CachedDownload{Version: "default"},
		LogLevel:       "error",
	})
	if err != nil {
		t.Skipf("temporal dev server unavailable: %v", err)
	}

	s := &stack{
		root:     moduleRoot(t),
		http:     &http.Client{Timeout: requestTimeout},
		temporal: devServer,
	}

	// Registered first so it runs last, after the services have logged their shutdown.
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}

		for _, p := range []*process{s.api, s.data, s.orchestrator} {
			if p != nil {
				t.Logf("==== %s ====\n%s", p.name, p.logs.String())
			}
		}
	})
	t.Cleanup(func() { _ = devServer.Stop() })

	s.binDir = buildServices(t, s.root, svcAPI, svcData, svcOrchestrator)

	names := []string{svcAPI, svcData, svcOrchestrator}

	// One port each for the service and for its management server.
	ports := freePorts(t, 2*len(names))
	apiPort, dataPort, orchestratorPort := ports[0], ports[1], ports[2]
	s.orchestratorAddr = net.JoinHostPort(loopback, strconv.Itoa(orchestratorPort))
	s.apiURL = "http://" + net.JoinHostPort(loopback, strconv.Itoa(apiPort))
	s.dataAddr = net.JoinHostPort(loopback, strconv.Itoa(dataPort))

	s.env = append(
		baseEnv(),
		"LAKTA_MODULES__DB__PGX__MAIN__DSN="+createDatabase(t),
		"LAKTA_MODULES__WORKFLOWS__TEMPORAL__DEFAULT__TARGET="+devServer.FrontendHostPort(),
		"LAKTA_MODULES__GRPC__CLIENT__DATA__TARGET="+s.dataAddr,
		"LAKTA_MODULES__GRPC__CLIENT__ORCHESTRATOR__TARGET="+s.orchestratorAddr,
		"LAKTA_MODULES__GRPC__SERVER__DEFAULT__HOST="+loopback,
		"LAKTA_MODULES__HTTP__FIBER__DEFAULT__HOST="+loopback,
		envFiberPort+"="+strconv.Itoa(apiPort),
	)

	s.management = make(map[string]string, len(names))

	for i, name := range names {
		port := strconv.Itoa(ports[len(names)+i])
		instance := envManagement + strings.ToUpper(name)

		s.management[name] = "http://" + net.JoinHostPort(loopback, port)
		s.env = append(s.env, instance+"__HOST="+loopback, instance+"__PORT="+port)
	}

	s.loadSchema(t)

	s.data = s.start(t, svcData, envGRPCServerPort+"="+strconv.Itoa(dataPort))
	s.orchestrator = s.start(t, svcOrchestrator, envGRPCServerPort+"="+strconv.Itoa(orchestratorPort))
	s.api = s.start(t, svcAPI)

	awaitGRPCHealth(t, s.data, s.dataAddr)
	awaitGRPCHealth(t, s.orchestrator, s.orchestratorAddr)
	awaitHTTPHealth(t, s.api, s.http, s.apiURL)

	return s
}

func moduleRoot(t *testing.T) string {
	t.Helper()

	root, err := filepath.Abs("..")
	testza.AssertNoError(t, err)

	return root
}

// baseEnv is the caller's environment without its LAKTA_ variables (the test
// decides the whole configuration), plus what any service needs to run here:
// plain log lines to match on, no OTLP exporter, as no collector is running,
// and no drain delay, as nothing routes traffic to a service a case stops
// (the drain cases set their own).
func baseEnv() []string {
	var env []string

	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, envPrefix) {
			env = append(env, kv)
		}
	}

	return append(
		env,
		"LAKTA_MODULES__LOGGING__TINT__DEFAULT__NATIVE__NO_COLOR=true",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__EXPORTERS__TRACES=none",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__EXPORTERS__METRICS=none",
		"LAKTA_MODULES__OTEL__OTEL__DEFAULT__EXPORTERS__LOGS=none",
		envDrainDelay+"=0s",
	)
}

func buildServices(t *testing.T, root string, names ...string) string {
	t.Helper()

	binDir := t.TempDir()

	args := make([]string, 0, len(names)+3) // "build", "-o" and the output directory
	args = append(args, "build", "-o", binDir+string(filepath.Separator))
	for _, name := range names {
		args = append(args, "./"+name)
	}

	cmd := exec.CommandContext(t.Context(), "go", args...) //nolint:gosec // builds this module's own packages
	cmd.Dir = root
	// The services have no cgo; without this the build would need whatever C
	// compiler a -race run of this test points CC at.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	return binDir
}

// freePorts returns n distinct ports nothing listens on. The listeners are
// held open together so the kernel cannot hand out the same port twice.
func freePorts(t *testing.T, n int) []int {
	t.Helper()

	var lc net.ListenConfig

	ports := make([]int, 0, n)
	listeners := make([]net.Listener, 0, n)

	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()

	for range n {
		l, err := lc.Listen(t.Context(), "tcp", net.JoinHostPort(loopback, "0"))
		if err != nil {
			t.Fatalf("find a free port: %v", err)
		}

		listeners = append(listeners, l)

		addr, ok := l.Addr().(*net.TCPAddr)
		if !ok {
			t.Fatalf("unexpected listener address %v", l.Addr())
		}

		ports = append(ports, addr.Port)
	}

	return ports
}

// createDatabase creates a database for this run and returns its DSN.
func createDatabase(t *testing.T) string {
	t.Helper()

	name := "lakta_e2e_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	create := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	drop := "DROP DATABASE IF EXISTS " + pgx.Identifier{name}.Sanitize() + " WITH (FORCE)"

	execSQL(t, postgresDSN+adminDB+dsnOptions, create)
	t.Cleanup(func() { execSQL(t, postgresDSN+adminDB+dsnOptions, drop) })

	return postgresDSN + name + dsnOptions
}

func execSQL(t *testing.T, dsn, sql string) {
	t.Helper()

	// Also runs from cleanups, where the test's own context is already cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), requestTimeout)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to postgres: %v", err)
	}

	defer func() { _ = conn.Close(ctx) }()

	if _, err = conn.Exec(ctx, sql); err != nil {
		t.Fatalf("postgres: %v", err)
	}
}

// loadSchema prepares the database the way the example means it to be done:
// the schema through the data service's own `migrate` subcommand (the service
// does not migrate on start unless migrations.run_on_start is set), then the
// demo rows of db_data.sql, which no service ever applies.
func (s *stack) loadSchema(t *testing.T) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), filepath.Join(s.binDir, svcData), "migrate") //nolint:gosec // runs the binary this test just built
	cmd.Dir = s.root
	cmd.Env = s.env

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("data migrate: %v\n%s", err, out)
	}

	seed, err := fs.ReadFile(os.DirFS(s.root), "db_data.sql")
	if err != nil {
		t.Fatalf("read seed: %v", err)
	}

	execSQL(t, s.dsn(t), string(seed))
}

func (s *stack) dsn(t *testing.T) string {
	t.Helper()

	const key = "LAKTA_MODULES__DB__PGX__MAIN__DSN="

	for _, kv := range s.env {
		if dsn, ok := strings.CutPrefix(kv, key); ok {
			return dsn
		}
	}

	t.Fatal("no DSN in the service environment")

	return ""
}

// start runs a service from the module root, where the example's lakta.yaml
// is, with the stack's overrides on top.
func (s *stack) start(t *testing.T, name string, env ...string) *process {
	t.Helper()

	// The process must outlive the test's context to be stopped with SIGTERM.
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), filepath.Join(s.binDir, name)) //nolint:gosec // runs the binary this test just built
	cmd.Dir = s.root
	cmd.Env = slices.Concat(s.env, env)

	p := &process{name: name, cmd: cmd, logs: &logBuffer{}, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.logs, p.logs

	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}

	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()

	t.Cleanup(func() { p.stop(t) })

	return p
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}

		time.Sleep(pollInterval)
	}
}

// awaitReady polls probe until it succeeds, giving up at once when the process dies.
func awaitReady(t *testing.T, p *process, probe func(ctx context.Context) bool) {
	t.Helper()

	eventually(t, readyTimeout, p.name+" to report healthy", func() bool {
		select {
		case <-p.exited:
			t.Fatalf("%s exited during startup: %v", p.name, p.waitErr)
		default:
		}

		ctx, cancel := context.WithTimeout(t.Context(), probeTimeout)
		defer cancel()

		return probe(ctx)
	})
}

func awaitGRPCHealth(t *testing.T, p *process, addr string) {
	t.Helper()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc client for %s: %v", p.name, err)
	}

	defer func() { _ = conn.Close() }()

	health := healthpb.NewHealthClient(conn)

	awaitReady(t, p, func(ctx context.Context) bool {
		// The first dial races the server's listener; do not sit out its backoff.
		conn.ResetConnectBackoff()

		resp, err := health.Check(ctx, &healthpb.HealthCheckRequest{})

		return err == nil && resp.GetStatus() == healthpb.HealthCheckResponse_SERVING
	})
}

func awaitHTTPHealth(t *testing.T, p *process, client *http.Client, base string) {
	t.Helper()

	awaitReady(t, p, func(ctx context.Context) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+pathHealth, nil)
		if err != nil {
			return false
		}

		resp, err := client.Do(req)
		if err != nil {
			return false
		}

		defer func() { _ = resp.Body.Close() }()

		return resp.StatusCode == http.StatusOK
	})
}

// scrape reads a service's /metrics; accept is the format asked for, empty for
// the default one.
func (s *stack) scrape(t *testing.T, service, accept string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.management[service]+"/metrics", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}

	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	resp, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("scrape %s: %v", service, err)
	}

	defer func() { _ = resp.Body.Close() }()

	var buf bytes.Buffer
	if _, err = buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("scrape %s: read body: %v", service, err)
	}

	testza.AssertEqual(t, http.StatusOK, resp.StatusCode, "%s /metrics", service)

	return buf.String()
}

// awaitSeries waits for the service to expose a sample of metric carrying every
// one of labels. A request is measured when it ends, which can be just after
// its response was read.
func (s *stack) awaitSeries(t *testing.T, service, metric string, labels ...string) {
	t.Helper()

	eventually(t, logTimeout, service+" to expose "+metric+" with "+strings.Join(labels, ", "), func() bool {
		return len(seriesWith(s.scrape(t, service, ""), metric, labels...)) > 0
	})
}

// seriesWith returns the samples of metric in an exposition whose line contains
// every one of parts.
func seriesWith(exposition, metric string, parts ...string) []string {
	var matched []string

	for line := range strings.SplitSeq(exposition, "\n") {
		if strings.HasPrefix(line, metric+"{") && containsAll(line, parts...) {
			matched = append(matched, line)
		}
	}

	return matched
}

// call sends one request to the api service. An empty body sends none and an
// empty requestID leaves the header out.
func (s *stack) call(t *testing.T, method, path, body, requestID string) reply {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, s.apiURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	if requestID != "" {
		req.Header.Set(requestIDHeader, requestID)
	}

	resp, err := s.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	defer func() { _ = resp.Body.Close() }()

	var buf bytes.Buffer
	if _, err = buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("%s %s: read body: %v", method, path, err)
	}

	return reply{
		status:      resp.StatusCode,
		contentType: resp.Header.Get("Content-Type"),
		requestID:   resp.Header.Get(requestIDHeader),
		body:        buf.Bytes(),
	}
}

// decodeOK reads the body of a response that must be a 200.
func (r reply) decodeOK(t *testing.T, into any) {
	t.Helper()

	if r.status != http.StatusOK {
		t.Fatalf("status %d, want %d: %s", r.status, http.StatusOK, r.body)
	}

	if err := json.Unmarshal(r.body, into); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
}

// problem reads an error response, which must be problem+json with the wanted
// status and nothing internal in it.
func (r reply) problem(t *testing.T, status int) problem {
	t.Helper()

	testza.AssertEqual(t, status, r.status, string(r.body))
	testza.AssertEqual(t, problemJSON, r.contentType)
	assertNoInternals(t, r.body)

	var p problem

	dec := json.NewDecoder(bytes.NewReader(r.body))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&p); err != nil {
		t.Fatalf("decode problem %s: %v", r.body, err)
	}

	testza.AssertEqual(t, status, p.Status)

	return p
}

// assertNoInternals fails when an error body mentions how the service is
// built: the callee, the driver, the error chain.
func assertNoInternals(t *testing.T, body []byte, more ...string) {
	t.Helper()

	text := strings.ToLower(string(body))

	for _, internal := range append([]string{"rpc", "downstream", "sql", "postgres", "pgx", "stacktrace", "oops", ".go"}, more...) {
		testza.AssertNotContains(t, text, internal)
	}
}

func requestIDAttr(id string) string {
	return "request_id=" + id
}

func orderBody(t *testing.T, menuItemID string) string {
	t.Helper()

	return orderBodyFor(t, seedCustomer, menuItemID)
}

func orderBodyFor(t *testing.T, customerID, menuItemID string) string {
	t.Helper()

	body, err := json.Marshal(orderRequest{
		CustomerID:      customerID,
		RestaurantID:    seedRestaurant,
		DeliveryAddress: "1 Test St",
		Items:           []orderRequestItem{{MenuItemID: menuItemID, Quantity: orderQuantity}},
	})
	if err != nil {
		t.Fatalf("encode order: %v", err)
	}

	return string(body)
}

// awaitOrderReady polls the order until the workflow has driven it to READY.
func (s *stack) awaitOrderReady(t *testing.T, id string) *v1.Order {
	t.Helper()

	var got orderReply

	eventually(t, workflowTimeout, "order "+id+" to be READY", func() bool {
		got = orderReply{}
		s.call(t, http.MethodGet, pathOrders+"/"+id, "", "").decodeOK(t, &got)

		return got.Order.GetStatus() == v1.OrderStatus_ORDER_STATUS_READY
	})

	return got.Order
}
