package connect_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	testv1 "github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1"
	"github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1/testv1connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/protobuf/proto"
)

const (
	healthPath    = "/healthz"
	internalError = "internal error"
)

// callTrace records which interceptors a call passed, outer to inner.
type callTrace struct {
	mu    sync.Mutex
	names []string
}

func (c *callTrace) add(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = append(c.names, name)
}

func (c *callTrace) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.names...)
}

func (c *callTrace) tag(name string) tagInterceptor { return tagInterceptor{trace: c, name: name} }

// tagInterceptor is a full interceptor (unary + streaming) that only records its name.
type tagInterceptor struct {
	trace *callTrace
	name  string
}

func (i tagInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		i.trace.add(i.name)
		return next(ctx, req)
	}
}

func (tagInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i tagInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		i.trace.add(i.name)
		return next(ctx, conn)
	}
}

// foreignError stands in for an error of a library the app does not own.
type foreignError struct{}

func (foreignError) Error() string { return "driver: no rows in result set" }

func foreignMappers() *apperrors.Mappers {
	return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
		var foreign foreignError
		if !stderrors.As(err, &foreign) {
			return nil, false
		}
		return apperrors.NotFound("row not found"), true
	})
}

func validateService(_ context.Context, hopts []connect.HandlerOption) (string, http.Handler) {
	return testv1connect.NewValidateServiceHandler(validateServer{}, hopts...)
}

func checkEmail(t *testing.T, base, email string) error {
	t.Helper()
	client := testv1connect.NewValidateServiceClient(h2cClient(), base)
	_, err := client.Check(t.Context(), connect.NewRequest(&testv1.CheckRequest{Email: email}))
	return err //nolint:wrapcheck // tests inspect the raw error
}

func initOnly(t *testing.T, opts ...connectmod.Option) error {
	t.Helper()
	opts = append([]connectmod.Option{func(c *connectmod.Config) {
		c.Host = loopbackHost
		c.Port = 0
	}}, opts...)
	return lakta.InitModule(lakta.NewContext(t.Context()), connectmod.NewModule(opts...)) //nolint:wrapcheck // tests inspect the raw error
}

func get(t *testing.T, url string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	testza.AssertNil(t, err)
	resp, err := http.DefaultClient.Do(req)
	testza.AssertNil(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestSlots_RunInSlotOrderNotOptionOrder(t *testing.T) {
	t.Parallel()

	trace := &callTrace{}
	base, _ := startBehavior(t,
		connectmod.WithInterceptors(trace.tag("user-1")),
		connectmod.WithSlot(connectmod.SlotUser, trace.tag("user-2")),
		connectmod.WithSlot(connectmod.SlotAuthz, trace.tag("authz")),
		connectmod.WithSlot(connectmod.SlotAuth, trace.tag("auth-1")),
		connectmod.WithSlot(connectmod.SlotAuth, func() connect.Interceptor { return trace.tag("auth-2") }),
		connectmod.WithSlot(connectmod.SlotLimits, trace.tag("limits")),
		connectmod.WithSlot(connectmod.SlotTelemetry, trace.tag("telemetry")),
	)

	_, err := echo(t, base, "hi")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, []string{"telemetry", "limits", "auth-1", "auth-2", "authz", "user-1", "user-2"}, trace.seen())
}

func TestSlots_PlainInterceptorValueIsAccepted(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t, connectmod.WithSlot(connectmod.SlotUser, connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			resp, err := next(ctx, req)
			if err == nil {
				resp.Header().Set("X-Plain", "yes")
			}
			return resp, err
		}
	})))

	resp, err := echo(t, base, "hi")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "yes", resp.Header().Get("X-Plain"))
}

func TestReplaceSlot_RemovesBuiltIn(t *testing.T) {
	t.Parallel()

	trace := &callTrace{}
	base, _ := startBehavior(t, connectmod.ReplaceSlot(connectmod.SlotRequestID, trace.tag("own")))

	resp, err := echo(t, base, "hi")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "", resp.Header().Get(connectmod.RequestIDHeader))
	testza.AssertEqual(t, []string{"own"}, trace.seen())
}

func TestReplaceSlot_WithoutValuesLeavesSlotEmpty(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t, connectmod.WithService(validateService))
	testza.AssertEqual(t, connect.CodeInvalidArgument, connect.CodeOf(checkEmail(t, base, "not-an-email")))

	base, _ = startBehavior(t, connectmod.WithService(validateService), connectmod.ReplaceSlot(connectmod.SlotValidate))
	testza.AssertNil(t, checkEmail(t, base, "not-an-email"))

	err := initOnly(t, connectmod.ReplaceSlot(connectmod.SlotValidate), connectmod.WithRequiredSlots(connectmod.SlotValidate))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: validate")
}

// countingValidator accepts every message.
type countingValidator struct{ calls atomic.Int32 }

func (v *countingValidator) Validate(proto.Message, ...protovalidate.ValidationOption) error {
	v.calls.Add(1)
	return nil
}

func TestNewValidation_UsesTheGivenValidator(t *testing.T) {
	t.Parallel()

	validator := &countingValidator{}
	base, _ := startBehavior(t,
		connectmod.WithService(validateService),
		connectmod.ReplaceSlot(connectmod.SlotValidate, connectmod.NewValidation(validator)),
	)

	testza.AssertNil(t, checkEmail(t, base, "not-an-email"))
	testza.AssertEqual(t, int32(1), validator.calls.Load())
}

// shedAll stands in for a limiter that rejects with a Connect error of its own.
type shedAll struct{}

func (shedAll) WrapUnary(connect.UnaryFunc) connect.UnaryFunc {
	return func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
		return nil, connect.NewError(connect.CodeResourceExhausted, stderrors.New("rate limit exceeded"))
	}
}

func (shedAll) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (shedAll) WrapStreamingHandler(connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(context.Context, connect.StreamingHandlerConn) error {
		return connect.NewError(connect.CodeResourceExhausted, stderrors.New("rate limit exceeded"))
	}
}

func TestBoundary_LimiterRejectionKeepsItsStatus(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t, connectmod.WithSlot(connectmod.SlotLimits, shedAll{}))

	_, err := echo(t, base, "hi")
	var cerr *connect.Error
	testza.AssertTrue(t, stderrors.As(err, &cerr))
	testza.AssertEqual(t, connect.CodeResourceExhausted, cerr.Code())
	testza.AssertEqual(t, "rate limit exceeded", cerr.Message())

	client := testv1connect.NewEchoServiceClient(h2cClient(), base)
	stream, err := client.EchoStream(t.Context(), connect.NewRequest(&testv1.EchoRequest{Message: "hi"}))
	testza.AssertNil(t, err)
	for stream.Receive() {
		t.Fatal("a shed stream must not deliver messages")
	}
	testza.AssertEqual(t, connect.CodeResourceExhausted, connect.CodeOf(stream.Err()))
}

func TestBoundary_NativeErrorFromHandlerKeepsItsStatus(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t)
	_, err := echo(t, base, "native")

	var cerr *connect.Error
	testza.AssertTrue(t, stderrors.As(err, &cerr))
	testza.AssertEqual(t, connect.CodeFailedPrecondition, cerr.Code())
	testza.AssertEqual(t, "not ready yet", cerr.Message())
}

func TestBoundary_ForeignErrorIsOpaqueInternal(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t)
	_, err := echo(t, base, "foreign")

	var cerr *connect.Error
	testza.AssertTrue(t, stderrors.As(err, &cerr))
	testza.AssertEqual(t, connect.CodeInternal, cerr.Code())
	testza.AssertEqual(t, internalError, cerr.Message())
}

func TestBoundary_MapperFromDIRendersForeignError(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithService(echoService),
	)
	// The mappers are listed after the server: the boundary's parameter orders them.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(foreignMappers))

	_, err := echo(t, "http://"+testkit.WaitForAddr(t, m).String(), "foreign")
	testza.AssertEqual(t, connect.CodeNotFound, connect.CodeOf(err))
	testza.AssertContains(t, err.Error(), "row not found")
	testza.AssertNotContains(t, err.Error(), "driver")
}

func TestNewErrorBoundary_UsesTheGivenMappers(t *testing.T) {
	t.Parallel()

	base, _ := startBehavior(t, connectmod.ReplaceSlot(connectmod.SlotErrorBoundary, connectmod.NewErrorBoundary(foreignMappers())))

	_, err := echo(t, base, "foreign")
	testza.AssertEqual(t, connect.CodeNotFound, connect.CodeOf(err))

	_, err = echo(t, base, "native")
	testza.AssertEqual(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}

func TestSlots_SecuritySlotMustWrapStreams(t *testing.T) {
	t.Parallel()

	unaryOnly := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc { return next })

	for name, opt := range map[string]connectmod.Option{
		"auth":  connectmod.WithSlot(connectmod.SlotAuth, unaryOnly),
		"authz": connectmod.WithSlot(connectmod.SlotAuthz, func() connect.Interceptor { return unaryOnly }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := initOnly(t, opt, connectmod.WithService(echoService))
			testza.AssertNotNil(t, err)
			testza.AssertContains(t, err.Error(), "in the "+name+" slot does not wrap streaming handlers")
		})
	}

	testza.AssertNil(t, initOnly(t, connectmod.WithSlot(connectmod.SlotUser, unaryOnly), connectmod.WithService(echoService)))
}

func echoServiceIgnoringOptions(context.Context, []connect.HandlerOption) (string, http.Handler) {
	return testv1connect.NewEchoServiceHandler(behaviorServer{})
}

func TestRequiredSlots_RegistrarIgnoringOptionsFailsInit(t *testing.T) {
	t.Parallel()

	err := initOnly(t,
		connectmod.WithRequiredSlots(connectmod.SlotAuth),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAll{}),
		connectmod.WithService(echoServiceIgnoringOptions),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "/test.v1.EchoService/ was built without the handler options")

	testza.AssertNil(t, initOnly(t, connectmod.WithService(echoServiceIgnoringOptions)))
}

func TestRequiredSlots_UnprotectedHandlerIsAllowed(t *testing.T) {
	t.Parallel()

	teapot := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })

	base, _ := startBehavior(t,
		connectmod.WithRequiredSlots(connectmod.SlotAuth),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAll{}),
		connectmod.WithUnprotectedHandler(healthPath, teapot),
		connectmod.WithUnprotectedHandler("/hook", func() http.Handler { return teapot }),
	)

	testza.AssertEqual(t, http.StatusTeapot, get(t, base+healthPath))
	testza.AssertEqual(t, http.StatusTeapot, get(t, base+"/hook"))

	_, err := echo(t, base, "hi")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

// A later WithHandler on the same path withdraws the acknowledgement.
func TestRequiredSlots_PlainHandlerOverUnprotectedFailsInit(t *testing.T) {
	t.Parallel()

	err := initOnly(t,
		connectmod.WithRequiredSlots(connectmod.SlotAuth),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAll{}),
		connectmod.WithService(echoService),
		connectmod.WithUnprotectedHandler(healthPath, http.NotFoundHandler()),
		connectmod.WithHandler(healthPath, http.NotFoundHandler()),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, fmt.Sprintf("%+v", err), "WithUnprotectedHandler")
}
