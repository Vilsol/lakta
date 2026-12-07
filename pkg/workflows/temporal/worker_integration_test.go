//go:build integration

package temporal_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/lakta/pkg/testkit"
	pkgtemporal "github.com/Vilsol/lakta/pkg/workflows/temporal"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	sdktemporal "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

const (
	// The dev server release the SDK picks for itself.
	devServerVersion = "default"

	workflowDeadline = time.Minute
	activityTimeout  = 10 * time.Second
	retryInterval    = 10 * time.Millisecond
	// The dev server was seen to wait about a second before a retry however
	// short the interval, so each retry costs the tests a second.
	maxAttempts = 2

	guestName       = "ada"
	callerRequestID = "request-of-the-caller"
	orderGone       = "order not found"
	diskFull        = "disk full"

	// The activity types failingActivities registers, by method name.
	notFoundActivity    = "NotFound"
	unavailableActivity = "Unavailable"
	plainActivity       = "Plain"

	tracedInstance = "traced"

	startWorkflowSpan = "StartWorkflow:"
	runWorkflowSpan   = "RunWorkflow:"
	runActivitySpan   = "RunActivity:"
)

//nolint:gochecknoglobals // one dev server for every test in this file: each start costs seconds
var sharedDevServer struct {
	once sync.Once
	srv  *testsuite.DevServer
	err  error
}

// TestMain stops the shared dev server, which the first test needing it starts.
func TestMain(m *testing.M) {
	code := m.Run()
	if sharedDevServer.srv != nil {
		_ = sharedDevServer.srv.Stop()
	}

	os.Exit(code)
}

func devServer(t *testing.T) *testsuite.DevServer {
	t.Helper()

	sharedDevServer.once.Do(func() {
		// Not the test's context: the server outlives the test that starts it.
		sharedDevServer.srv, sharedDevServer.err = testsuite.StartDevServer(context.Background(), testsuite.DevServerOptions{
			CachedDownload: testsuite.CachedDownload{Version: devServerVersion},
			LogLevel:       "error",
		})
	})
	if sharedDevServer.err != nil {
		t.Skipf("temporal dev server unavailable: %v", sharedDevServer.err)
	}

	return sharedDevServer.srv
}

// application stands for the service code that takes the module's client from DI.
type application struct{ temporal client.Client }

// deployment is one running module with a worker on its own task queue.
type deployment struct {
	client client.Client
	queue  string
}

// deploy runs a module against the dev server next to the given modules and
// returns the client an application constructor receives.
func deploy(t *testing.T, modules []lakta.Module, options ...pkgtemporal.Option) *deployment {
	t.Helper()

	srv := devServer(t)
	d := &deployment{queue: t.Name()}
	options = append([]pkgtemporal.Option{func(c *pkgtemporal.Config) {
		c.Target = srv.FrontendHostPort()
		c.Insecure = true
		c.TaskQueue = d.queue
	}}, options...)

	modules = append(modules,
		pkgtemporal.NewModule(options...),
		lakta.Provide(func(c client.Client) *application {
			d.client = c
			return &application{temporal: c}
		}),
	)

	rh := testkit.NewRuntimeHarness(t, modules...)
	if d.client == nil {
		t.Fatalf("runtime did not boot: %v", rh.Shutdown())
	}

	return d
}

// run starts a workflow the way an application does and waits for its result.
func (d *deployment) run(ctx context.Context, t *testing.T, result any, workflowFunc any, args ...any) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, workflowDeadline)
	defer cancel()

	run, err := d.client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{TaskQueue: d.queue}, workflowFunc, args...)
	if err != nil {
		t.Fatalf("failed to start workflow: %v", err)
	}

	return run.Get(ctx, result) //nolint:wrapcheck // the tests assert on the error Temporal hands the caller
}

//nolint:ireturn // workflow.Context is the SDK's interface
func withActivityOptions(ctx workflow.Context) workflow.Context {
	ctx = workflow.WithLocalActivityOptions(ctx, workflow.LocalActivityOptions{StartToCloseTimeout: activityTimeout})

	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: activityTimeout,
		RetryPolicy:         &sdktemporal.RetryPolicy{InitialInterval: retryInterval, BackoffCoefficient: 1, MaximumAttempts: maxAttempts},
	})
}

func greetActivity(_ context.Context, name string) (string, error) { return "hello " + name, nil }

func greetLocalActivity(_ context.Context, name string) (string, error) { return "hi " + name, nil }

func greetWorkflow(ctx workflow.Context, name string) (string, error) {
	ctx = withActivityOptions(ctx)

	var greeting string
	err := workflow.ExecuteActivity(ctx, greetActivity, name).Get(ctx, &greeting)

	return greeting, err //nolint:wrapcheck // a workflow returns the activity's error as it is
}

func greetTwiceWorkflow(ctx workflow.Context, name string) ([]string, error) {
	ctx = withActivityOptions(ctx)

	var remote, local string
	err := errors.Join(
		workflow.ExecuteActivity(ctx, greetActivity, name).Get(ctx, &remote),
		workflow.ExecuteLocalActivity(ctx, greetLocalActivity, name).Get(ctx, &local),
	)

	return []string{remote, local}, err
}

func requestIDActivity(ctx context.Context) (string, error) { return lakta.RequestID(ctx), nil }

func requestIDOnRetryActivity(ctx context.Context) (string, error) {
	if activity.GetInfo(ctx).Attempt == 1 {
		return "", errors.New("the first attempt fails")
	}

	return lakta.RequestID(ctx), nil
}

// requestIDs is the request ID each kind of activity run saw.
type requestIDs struct {
	Activity string
	Retry    string
	Local    string
	Child    string
}

func requestIDChildWorkflow(ctx workflow.Context) (string, error) {
	ctx = withActivityOptions(ctx)

	var id string
	err := workflow.ExecuteActivity(ctx, requestIDActivity).Get(ctx, &id)

	return id, err //nolint:wrapcheck // a workflow returns the activity's error as it is
}

func requestIDWorkflow(ctx workflow.Context) (requestIDs, error) {
	ctx = withActivityOptions(ctx)

	var ids requestIDs
	err := errors.Join(
		workflow.ExecuteActivity(ctx, requestIDActivity).Get(ctx, &ids.Activity),
		workflow.ExecuteActivity(ctx, requestIDOnRetryActivity).Get(ctx, &ids.Retry),
		workflow.ExecuteLocalActivity(ctx, requestIDActivity).Get(ctx, &ids.Local),
		workflow.ExecuteChildWorkflow(ctx, requestIDChildWorkflow).Get(ctx, &ids.Child),
	)

	return ids, err
}

func registerRequestID(w worker.Worker) {
	w.RegisterWorkflow(requestIDWorkflow)
	w.RegisterWorkflow(requestIDChildWorkflow)
	w.RegisterActivity(requestIDActivity)
	w.RegisterActivity(requestIDOnRetryActivity)
}

// failingActivities counts the attempts Temporal makes at each failure.
type failingActivities struct {
	notFound    atomic.Int32
	unavailable atomic.Int32
	plain       atomic.Int32
}

func (f *failingActivities) NotFound(context.Context) error {
	f.notFound.Add(1)
	return apperrors.NotFound(orderGone)
}

func (f *failingActivities) Unavailable(context.Context) error {
	f.unavailable.Add(1)
	return apperrors.Unavailable("inventory is down")
}

func (f *failingActivities) Plain(context.Context) error {
	f.plain.Add(1)
	return errors.New(diskFull)
}

func (f *failingActivities) register(w worker.Worker) {
	w.RegisterWorkflow(failingWorkflow)
	w.RegisterActivity(f)
}

func failingWorkflow(ctx workflow.Context, activityType string) error {
	ctx = withActivityOptions(ctx)

	return workflow.ExecuteActivity(ctx, activityType).Get(ctx, nil) //nolint:wrapcheck // a workflow returns the activity's error as it is
}

// activityFailure runs failingWorkflow on one activity and returns what the
// workflow's caller is told about it.
func (d *deployment) activityFailure(t *testing.T, activityType string) (*sdktemporal.ActivityError, *sdktemporal.ApplicationError) {
	t.Helper()

	err := d.run(t.Context(), t, nil, failingWorkflow, activityType)

	var activityErr *sdktemporal.ActivityError
	var appErr *sdktemporal.ApplicationError
	if !errors.As(err, &activityErr) || !errors.As(err, &appErr) {
		t.Fatalf("workflow did not fail with an activity's application error: %v", err)
	}

	return activityErr, appErr
}

// taskLog is a pipeline middleware recording the tasks it is given.
type taskLog struct {
	mu    sync.Mutex
	tasks []lakta.Task
}

func (l *taskLog) middleware(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
	l.mu.Lock()
	l.tasks = append(l.tasks, task)
	l.mu.Unlock()

	return next(ctx)
}

func (l *taskLog) seen() []lakta.Task {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]lakta.Task(nil), l.tasks...)
}

type countingWorkerInterceptor struct {
	interceptor.WorkerInterceptorBase

	workflows  atomic.Int32
	activities atomic.Int32
}

//nolint:ireturn // the signature of interceptor.WorkerInterceptor
func (c *countingWorkerInterceptor) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	c.activities.Add(1)
	return next
}

//nolint:ireturn // the signature of interceptor.WorkerInterceptor
func (c *countingWorkerInterceptor) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	c.workflows.Add(1)
	return next
}

type countingClientInterceptor struct {
	interceptor.ClientInterceptorBase

	starts atomic.Int32
}

//nolint:ireturn // the signature of interceptor.ClientInterceptor
func (c *countingClientInterceptor) InterceptClient(next interceptor.ClientOutboundInterceptor) interceptor.ClientOutboundInterceptor {
	outbound := &countingClientOutbound{parent: c}
	outbound.Next = next

	return outbound
}

type countingClientOutbound struct {
	interceptor.ClientOutboundInterceptorBase

	parent *countingClientInterceptor
}

//nolint:ireturn // the signature of interceptor.ClientOutboundInterceptor
func (o *countingClientOutbound) ExecuteWorkflow(ctx context.Context, in *interceptor.ClientExecuteWorkflowInput) (client.WorkflowRun, error) {
	o.parent.starts.Add(1)
	return o.Next.ExecuteWorkflow(ctx, in) //nolint:wrapcheck // an interceptor passes the result through
}

func TestWorker_ActivitiesRunThroughThePipelineAndWorkflowsDoNot(t *testing.T) {
	t.Parallel()

	tasks := &taskLog{}
	workerSide := &countingWorkerInterceptor{}
	clientSide := &countingClientInterceptor{}

	d := deploy(t, nil,
		pkgtemporal.WithName("shipping"),
		pkgtemporal.WithRegistrar(func(w worker.Worker) {
			w.RegisterWorkflow(greetTwiceWorkflow)
			w.RegisterActivity(greetActivity)
		}),
		pkgtemporal.WithSlot(lakta.SlotUser, lakta.TaskMiddleware(tasks.middleware)),
		pkgtemporal.WithWorkerInterceptor(workerSide),
		pkgtemporal.WithClientInterceptor(clientSide),
	)

	var greetings []string
	testza.AssertNil(t, d.run(t.Context(), t, &greetings, greetTwiceWorkflow, guestName))
	testza.AssertEqual(t, []string{"hello " + guestName, "hi " + guestName}, greetings)

	// Nothing but the two activities: the workflow itself is not a task of the pipeline.
	testza.AssertEqual(t, []lakta.Task{
		{Kind: lakta.TaskActivity, Name: "greetActivity", Instance: "shipping"},
		{Kind: lakta.TaskActivity, Name: "greetLocalActivity", Instance: "shipping"},
	}, tasks.seen())

	testza.AssertEqual(t, int32(1), clientSide.starts.Load())
	testza.AssertEqual(t, int32(2), workerSide.activities.Load())
	testza.AssertGreaterOrEqual(t, workerSide.workflows.Load(), int32(1), "a native worker interceptor is how workflows are intercepted")
}

func TestWorker_RequestIDOfTheStartingCallReachesEveryActivity(t *testing.T) {
	t.Parallel()

	d := deploy(t, nil, pkgtemporal.WithRegistrar(registerRequestID))

	var ids requestIDs
	testza.AssertNil(t, d.run(lakta.WithRequestID(t.Context(), callerRequestID), t, &ids, requestIDWorkflow))
	testza.AssertEqual(t, requestIDs{Activity: callerRequestID, Retry: callerRequestID, Local: callerRequestID, Child: callerRequestID}, ids)
}

func TestWorker_RequestIDIsGeneratedPerActivityWhenTheCallHadNone(t *testing.T) {
	t.Parallel()

	d := deploy(t, nil, pkgtemporal.WithRegistrar(registerRequestID))

	var ids requestIDs
	testza.AssertNil(t, d.run(t.Context(), t, &ids, requestIDWorkflow))

	generated := len(lakta.NewRequestID())
	testza.AssertLen(t, ids.Activity, generated)
	testza.AssertLen(t, ids.Retry, generated)
	testza.AssertLen(t, ids.Local, generated)
	testza.AssertLen(t, ids.Child, generated)
	testza.AssertNotEqual(t, ids.Activity, ids.Child, "nothing ties the activities of such a workflow together")
}

func TestWorker_WorkflowAndActivityAreTracedOnce(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.WithoutCancel(t.Context())) })

	reader := sdkmetric.NewManualReader()
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	d := deploy(t,
		[]lakta.Module{lakta.Provide(func() (oteltrace.TracerProvider, otelmetric.MeterProvider) { return provider, meters })},
		pkgtemporal.WithName(tracedInstance),
		pkgtemporal.WithRegistrar(func(w worker.Worker) {
			w.RegisterWorkflow(greetWorkflow)
			w.RegisterActivity(greetActivity)
		}),
	)

	testza.AssertNil(t, d.run(t.Context(), t, nil, greetWorkflow, guestName))

	// The activity is measured like every other lakta task, by the pipeline
	// inside the span the SDK gave it.
	var collected metricdata.ResourceMetrics
	testza.AssertNil(t, reader.Collect(t.Context(), &collected))

	var runs []metricdata.HistogramDataPoint[float64]
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == telemetry.MetricTaskDuration {
				runs = m.Data.(metricdata.Histogram[float64]).DataPoints //nolint:forcetypeassert // the instrument is a histogram
			}
		}
	}

	testza.AssertLen(t, runs, 1)
	if len(runs) == 1 {
		testza.AssertEqual(t, uint64(1), runs[0].Count)
		testza.AssertEqual(t, attribute.NewSet(
			attribute.String(telemetry.AttrTaskKind, lakta.TaskActivity), attribute.String(telemetry.AttrProcedure, "greetActivity"),
			attribute.String(telemetry.AttrCode, telemetry.CodeOK), attribute.String(telemetry.AttrInstance, tracedInstance),
		), runs[0].Attributes)
	}

	parents := make(map[oteltrace.SpanID]oteltrace.SpanID)
	byOperation := make(map[string][]oteltrace.SpanID)
	for _, span := range recorder.Started() {
		attrs := attribute.NewSet(span.Attributes()...)
		instance, _ := attrs.Value(lakta.InstanceAttribute)
		testza.AssertEqual(t, tracedInstance, instance.AsString(), span.Name())

		id := span.SpanContext().SpanID()
		parents[id] = span.Parent().SpanID()

		operation, _, _ := strings.Cut(span.Name(), ":")
		byOperation[operation+":"] = append(byOperation[operation+":"], id)
	}

	testza.AssertLen(t, byOperation[startWorkflowSpan], 1, "the client traces the start: tracing is installed at all")
	testza.AssertLen(t, byOperation[runWorkflowSpan], 1)
	testza.AssertLen(t, byOperation[runActivitySpan], 1)
	if len(byOperation[startWorkflowSpan]) != 1 || len(byOperation[runActivitySpan]) != 1 {
		return
	}

	start := byOperation[startWorkflowSpan][0]
	ancestor := byOperation[runActivitySpan][0]
	for ancestor.IsValid() && ancestor != start {
		ancestor = parents[ancestor]
	}
	testza.AssertEqual(t, start, ancestor, "the activity span descends from the span of the call that started the workflow")
}

func TestWorker_AppErrorCodeDecidesRetries(t *testing.T) {
	t.Parallel()

	activities := &failingActivities{}
	d := deploy(t, nil, pkgtemporal.WithRegistrar(activities.register))

	activityErr, appErr := d.activityFailure(t, notFoundActivity)
	testza.AssertEqual(t, int32(1), activities.notFound.Load(), "a permanent code is not retried")
	testza.AssertEqual(t, string(apperrors.CodeNotFound), appErr.Type())
	testza.AssertTrue(t, appErr.NonRetryable())
	testza.AssertEqual(t, orderGone, appErr.Message())
	testza.AssertEqual(t, enumspb.RETRY_STATE_NON_RETRYABLE_FAILURE, activityErr.RetryState())

	activityErr, appErr = d.activityFailure(t, unavailableActivity)
	testza.AssertEqual(t, int32(maxAttempts), activities.unavailable.Load(), "a transient code is retried as long as the policy allows")
	testza.AssertEqual(t, string(apperrors.CodeUnavailable), appErr.Type())
	testza.AssertFalse(t, appErr.NonRetryable())
	testza.AssertEqual(t, enumspb.RETRY_STATE_MAXIMUM_ATTEMPTS_REACHED, activityErr.RetryState())

	activityErr, appErr = d.activityFailure(t, plainActivity)
	testza.AssertEqual(t, int32(maxAttempts), activities.plain.Load())
	testza.AssertEqual(t, "", appErr.Type(), "no code to name it after: the SDK leaves a plain error without a type")
	testza.AssertEqual(t, diskFull, appErr.Message())
	testza.AssertFalse(t, appErr.NonRetryable())
	testza.AssertEqual(t, enumspb.RETRY_STATE_MAXIMUM_ATTEMPTS_REACHED, activityErr.RetryState())
}

func TestWorker_EmptyErrorBoundaryRetriesEveryError(t *testing.T) {
	t.Parallel()

	activities := &failingActivities{}
	d := deploy(t, nil, pkgtemporal.WithRegistrar(activities.register), pkgtemporal.ReplaceSlot(lakta.SlotErrorBoundary))

	activityErr, appErr := d.activityFailure(t, notFoundActivity)
	testza.AssertEqual(t, int32(maxAttempts), activities.notFound.Load())
	testza.AssertEqual(t, "AppError", appErr.Type(), "the SDK names the failure after the Go type")
	testza.AssertFalse(t, appErr.NonRetryable())
	testza.AssertEqual(t, enumspb.RETRY_STATE_MAXIMUM_ATTEMPTS_REACHED, activityErr.RetryState())
}
