package temporal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/interceptor"
	sdktemporal "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

const (
	guest            = "ada"
	readyEntry       = "ready"
	constructedEntry = "constructed"
)

func greet(_ context.Context, name string) (string, error) { return "hello " + name, nil }

func requestIDActivity(ctx context.Context) (string, error) { return lakta.RequestID(ctx), nil }

func failingActivity(context.Context) error {
	return sdktemporal.NewNonRetryableApplicationError("no such order", "OrderNotFound", nil) //nolint:wrapcheck // the test asserts on the error's type
}

func requestIDWorkflow(ctx workflow.Context) (string, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})

	var id string
	err := workflow.ExecuteActivity(ctx, requestIDActivity).Get(ctx, &id)

	return id, err //nolint:wrapcheck // a workflow returns the activity's error as it is
}

// callLog is what the test doubles write to; it also stands in for an app
// dependency a constructor takes from DI.
type callLog struct{ calls []string }

func (l *callLog) middleware(name string) lakta.TaskMiddleware {
	return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		l.calls = append(l.calls, name)
		return next(ctx)
	}
}

type recordingWorkerInterceptor struct {
	interceptor.WorkerInterceptorBase

	name string
	log  *callLog
}

//nolint:ireturn // the signature of interceptor.WorkerInterceptor
func (r *recordingWorkerInterceptor) InterceptActivity(_ context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	inbound := &recordingActivityInbound{parent: r}
	inbound.Next = next

	return inbound
}

//nolint:ireturn // the signature of interceptor.WorkerInterceptor
func (r *recordingWorkerInterceptor) InterceptWorkflow(_ workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	r.log.calls = append(r.log.calls, r.name+" workflow")
	return next
}

type recordingActivityInbound struct {
	interceptor.ActivityInboundInterceptorBase

	parent *recordingWorkerInterceptor
}

func (i *recordingActivityInbound) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	i.parent.log.calls = append(i.parent.log.calls, i.parent.name)
	return i.Next.ExecuteActivity(ctx, in) //nolint:wrapcheck // an interceptor passes the result through
}

type recordingClientInterceptor struct {
	interceptor.ClientInterceptorBase

	name string
	log  *callLog
}

//nolint:ireturn // the signature of interceptor.ClientInterceptor
func (r *recordingClientInterceptor) InterceptClient(next interceptor.ClientOutboundInterceptor) interceptor.ClientOutboundInterceptor {
	r.log.calls = append(r.log.calls, r.name)
	return next
}

type headerFields map[string]*commonpb.Payload

func (h headerFields) Set(key string, value *commonpb.Payload) { h[key] = value }

func initPipelineModule(t *testing.T, h *testkit.Harness, options ...Option) *Module {
	t.Helper()

	m := NewModule(append([]Option{unreachable}, options...)...)
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	return m
}

// activityEnv runs activities under the worker options the module gives its workers.
func activityEnv(t *testing.T, h *testkit.Harness, m *Module) *testsuite.TestActivityEnvironment {
	t.Helper()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(m.config.WorkerOptions(h.Ctx(), m.workerInterceptors))

	return env
}

func activityRequestID(t *testing.T, options ...Option) string {
	t.Helper()

	h := testkit.NewHarness(t)
	env := activityEnv(t, h, initPipelineModule(t, h, options...))
	env.RegisterActivity(requestIDActivity)

	value, err := env.ExecuteActivity(requestIDActivity)
	testza.AssertNil(t, err)

	var id string
	testza.AssertNil(t, value.Get(&id))

	return id
}

func TestActivityPipeline_MiddlewareSeesTheTaskAndTheResultPassesThrough(t *testing.T) {
	t.Parallel()

	var seen []lakta.Task
	h := testkit.NewHarness(t)
	m := initPipelineModule(t, h,
		WithName("shipping"),
		WithSlot(lakta.SlotUser, func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
			seen = append(seen, task)
			return next(ctx)
		}),
	)

	env := activityEnv(t, h, m)
	env.RegisterActivity(greet)

	value, err := env.ExecuteActivity(greet, guest)
	testza.AssertNil(t, err)

	var greeting string
	testza.AssertNil(t, value.Get(&greeting))
	testza.AssertEqual(t, "hello "+guest, greeting)
	testza.AssertEqual(t, []lakta.Task{{Kind: lakta.TaskActivity, Name: "greet", Instance: "shipping"}}, seen)
}

func TestActivityPipeline_SlotOrderIsIndependentOfOptionOrder(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var idOutside, idInside string

	h := testkit.NewHarness(t)
	m := initPipelineModule(t, h,
		WithSlot(lakta.SlotUser, log.middleware("user 1")),
		WithSlot(lakta.SlotLimits, func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
			log.calls = append(log.calls, "limits")
			idInside = lakta.RequestID(ctx)
			return next(ctx)
		}),
		WithSlot(lakta.SlotUser, log.middleware("user 2")),
		WithSlot(lakta.SlotTelemetry, func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
			log.calls = append(log.calls, "telemetry")
			idOutside = lakta.RequestID(ctx)
			return next(ctx)
		}),
	)

	env := activityEnv(t, h, m)
	env.RegisterActivity(greet)
	_, err := env.ExecuteActivity(greet, guest)

	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"telemetry", "limits", "user 1", "user 2"}, log.calls)
	testza.AssertEqual(t, "", idOutside)
	testza.AssertNotEqual(t, "", idInside, "the default request ID slot runs between telemetry and limits")
}

func TestActivityPipeline_RequestIDIsGeneratedByDefault(t *testing.T) {
	t.Parallel()

	testza.AssertLen(t, activityRequestID(t), len(lakta.NewRequestID()))
}

func TestReplaceSlot_WithoutValuesRemovesTheDefault(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "", activityRequestID(t, ReplaceSlot(lakta.SlotRequestID)))
}

func TestReplaceSlot_DiscardsDefaultsAndEarlierEntries(t *testing.T) {
	t.Parallel()

	fixed := func(id string) lakta.TaskMiddleware {
		return func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
			return next(lakta.WithRequestID(ctx, id))
		}
	}

	id := activityRequestID(t,
		WithSlot(lakta.SlotRequestID, fixed("appended")),
		ReplaceSlot(lakta.SlotRequestID, fixed("replacement")),
	)
	testza.AssertEqual(t, "replacement", id)
}

func TestWithSlot_ConstructorTakesItsDependencyFromDI(t *testing.T) {
	t.Parallel()

	option := WithSlot(lakta.SlotUser, func(l *callLog) lakta.TaskMiddleware { return l.middleware("audit") })

	err := lakta.NewRuntime(NewModule(unreachable, option)).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency), "the constructor's parameter is a dependency of the module")

	log := &callLog{}
	h := testkit.WithValue(testkit.NewHarness(t), log)
	env := activityEnv(t, h, initPipelineModule(t, h, option))
	env.RegisterActivity(greet)
	_, err = env.ExecuteActivity(greet, guest)

	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"audit"}, log.calls)
}

func TestWithRequiredSlots_EmptySlotFailsInit(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := NewModule(unreachable, WithRequiredSlots(lakta.SlotAuth))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "auth")

	initPipelineModule(t, testkit.NewHarness(t), WithRequiredSlots(lakta.SlotAuth), WithSlot(lakta.SlotAuth, (&callLog{}).middleware("auth")))
}

func TestActivityPipeline_ActivityErrorReachesTemporalUnchanged(t *testing.T) {
	t.Parallel()

	var seen error
	h := testkit.NewHarness(t)
	m := initPipelineModule(t, h, WithSlot(lakta.SlotUser, func(ctx context.Context, _ lakta.Task, next func(context.Context) error) error {
		seen = next(ctx)
		return seen
	}))

	env := activityEnv(t, h, m)
	env.RegisterActivity(failingActivity)
	_, err := env.ExecuteActivity(failingActivity)

	var appErr *sdktemporal.ApplicationError
	testza.AssertTrue(t, errors.As(seen, &appErr), "middleware sees the activity's error")
	testza.AssertTrue(t, errors.As(err, &appErr))
	testza.AssertEqual(t, "OrderNotFound", appErr.Type())
	testza.AssertTrue(t, appErr.NonRetryable())
}

func TestWithWorkerInterceptor_RunsInsideThePipelineInTheOrderGiven(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	h := testkit.WithValue(testkit.NewHarness(t), log)
	m := initPipelineModule(t, h,
		WithWorkerInterceptor(&recordingWorkerInterceptor{name: readyEntry, log: log}),
		WithWorkerInterceptor(func(l *callLog) *recordingWorkerInterceptor {
			return &recordingWorkerInterceptor{name: constructedEntry, log: l}
		}),
		WithSlot(lakta.SlotUser, log.middleware("pipeline")),
	)

	// Tracing is not in the list: the worker gets it from the client.
	testza.AssertLen(t, m.workerInterceptors, 3)

	env := activityEnv(t, h, m)
	env.RegisterActivity(greet)
	_, err := env.ExecuteActivity(greet, guest)

	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"pipeline", readyEntry, constructedEntry}, log.calls)
}

func TestWithClientInterceptor_IsInstalledOnTheClient(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	h := testkit.WithValue(testkit.NewHarness(t), log)
	initPipelineModule(t, h,
		WithClientInterceptor(&recordingClientInterceptor{name: readyEntry, log: log}),
		WithClientInterceptor(func(l *callLog) interceptor.ClientInterceptor {
			return &recordingClientInterceptor{name: constructedEntry, log: l}
		}),
	)

	// The SDK wraps from the last interceptor to the first, so the first is outermost.
	testza.AssertEqual(t, []string{constructedEntry, readyEntry}, log.calls)
}

func TestModule_ConstructorsCoverRegistrarsSlotsAndInterceptors(t *testing.T) {
	t.Parallel()

	withoutOptions := len(NewModule().Constructors())
	m := NewModule(
		WithRegistrar(func(context.Context) {}),
		WithSlot(lakta.SlotUser, (&callLog{}).middleware("user")),
		WithWorkerInterceptor(&recordingWorkerInterceptor{}),
		WithClientInterceptor(&recordingClientInterceptor{}),
	)

	testza.AssertEqual(t, 3, withoutOptions, "the default telemetry, request ID and error boundary slots")
	testza.AssertLen(t, m.Constructors(), withoutOptions+4)
}

func TestOptions_RejectWrongShapes(t *testing.T) {
	t.Parallel()

	testza.AssertPanics(t, func() { WithSlot(lakta.SlotUser, "not a middleware") })
	testza.AssertPanics(t, func() { ReplaceSlot(lakta.SlotUser, func() int { return 0 }) })
	testza.AssertPanics(t, func() { WithWorkerInterceptor(&recordingClientInterceptor{}) })
	testza.AssertPanics(t, func() { WithClientInterceptor(func() string { return "" }) })
}

// runRequestIDWorkflow starts requestIDWorkflow the way the module's client and
// worker would, with header as what the starting call sent.
func runRequestIDWorkflow(t *testing.T, header *commonpb.Header, options ...Option) string {
	t.Helper()

	h := testkit.NewHarness(t)
	m := initPipelineModule(t, h, options...)

	var suite testsuite.WorkflowTestSuite
	suite.SetContextPropagators(m.config.ClientOptions(nil, nil).ContextPropagators)
	suite.SetHeader(header)

	env := suite.NewTestWorkflowEnvironment()
	env.SetWorkerOptions(m.config.WorkerOptions(h.Ctx(), m.workerInterceptors))
	env.RegisterWorkflow(requestIDWorkflow)
	env.RegisterActivity(requestIDActivity)
	env.ExecuteWorkflow(requestIDWorkflow)

	testza.AssertNil(t, env.GetWorkflowError())

	var id string
	testza.AssertNil(t, env.GetWorkflowResult(&id))

	return id
}

func TestRequestID_ReachesTheActivityFromTheCallThatStartedTheWorkflow(t *testing.T) {
	t.Parallel()

	// What the client does when a request starts a workflow.
	fields := headerFields{}
	testza.AssertNil(t, requestIDPropagator{}.Inject(lakta.WithRequestID(t.Context(), "request-1"), fields))

	testza.AssertEqual(t, "request-1", runRequestIDWorkflow(t, &commonpb.Header{Fields: fields}))
}

func TestRequestID_IsGeneratedForTheActivityWhenNothingWasPropagated(t *testing.T) {
	t.Parallel()

	fields := headerFields{}
	testza.AssertNil(t, requestIDPropagator{}.Inject(t.Context(), fields))
	testza.AssertLen(t, fields, 0)

	testza.AssertLen(t, runRequestIDWorkflow(t, &commonpb.Header{Fields: fields}), len(lakta.NewRequestID()))
}

func TestActivityPipeline_DoesNotWrapWorkflows(t *testing.T) {
	t.Parallel()

	var seen []lakta.Task
	log := &callLog{}

	runRequestIDWorkflow(t, nil,
		WithSlot(lakta.SlotUser, func(ctx context.Context, task lakta.Task, next func(context.Context) error) error {
			seen = append(seen, task)
			return next(ctx)
		}),
		WithWorkerInterceptor(&recordingWorkerInterceptor{name: "native", log: log}),
	)

	testza.AssertEqual(t, []lakta.Task{{Kind: lakta.TaskActivity, Name: "requestIDActivity", Instance: lakta.DefaultInstance}}, seen)
	testza.AssertContains(t, log.calls, "native workflow", "workflows are intercepted natively")
}
