package connect_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	testv1 "github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1"
	"github.com/Vilsol/lakta/pkg/http/connect/internal/gen/test/v1/testv1connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

type salutation struct{ prefix string }

func newSalutation() *salutation { return &salutation{prefix: "Hey "} }

func newEchoService(s *salutation) connectmod.ServiceRegistrar {
	return func(_ context.Context, opts []connect.HandlerOption) (string, http.Handler) {
		return testv1connect.NewEchoServiceHandler(echoServer{prefix: s.prefix}, opts...)
	}
}

func newSalutationHandler(s *salutation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(s.prefix))
	})
}

func TestConnectModule_ConstructorsReceiveDependencies(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithService(newEchoService),
		connectmod.WithHandler("/salutation", newSalutationHandler),
	)

	// The provider is listed after its consumer: order comes from the signature.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newSalutation))
	addr := testkit.WaitForAddr(t, m).String()

	client := testv1connect.NewEchoServiceClient(h2cClient(), "http://"+addr)
	resp, err := client.Echo(context.Background(), connect.NewRequest(&testv1.EchoRequest{Message: "there"}))
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "Hey there", resp.Msg.GetMessage())

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/salutation", nil)
	testza.AssertNil(t, err)
	raw, err := http.DefaultClient.Do(req)
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = raw.Body.Close() })

	body, err := io.ReadAll(raw.Body)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "Hey ", string(body))
}

func TestConnectModule_ConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	for name, opt := range map[string]connectmod.Option{
		"service": connectmod.WithService(newEchoService),
		"handler": connectmod.WithHandler("/salutation", newSalutationHandler),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := lakta.NewRuntime(connectmod.NewModule(opt)).Validate()
			testza.AssertTrue(t, stderrors.Is(err, lakta.ErrUnmetDependency))
			testza.AssertContains(t, err.Error(), "salutation")
		})
	}
}

func TestConnectModule_ConstructorWrongResultFailsInit(t *testing.T) {
	t.Parallel()

	for name, opt := range map[string]connectmod.Option{
		"service": connectmod.WithService(newSalutation),
		"handler": connectmod.WithHandler("/salutation", newSalutation),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := lakta.InitModule(lakta.NewContext(t.Context()), connectmod.NewModule(opt))
			testza.AssertNotNil(t, err)
			testza.AssertContains(t, err.Error(), "newSalutation")
			testza.AssertContains(t, err.Error(), "*connect_test.salutation")
		})
	}
}

// A constructed handler is still a handler mounted outside the slot chain.
func TestRequiredSlots_ConstructedHandlerOutsideChainFailsInit(t *testing.T) {
	t.Parallel()

	err := runInit(t,
		connectmod.WithRequiredSlots(connectmod.SlotAuth),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAllSlot()),
		connectmod.WithService(echoService),
		connectmod.WithHandler("/healthz", http.NotFoundHandler),
	)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, fmt.Sprintf("%+v", err), "/healthz")
}

// A constructed service gets the slot chain like any other registrar.
func TestRequiredSlots_ConstructedServiceRunsThroughSlots(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithRequiredSlots(connectmod.SlotAuth),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAllSlot()),
		connectmod.WithService(newEchoService),
	)
	testkit.NewRuntimeHarness(t, lakta.Provide(newSalutation), m)

	client := testv1connect.NewEchoServiceClient(h2cClient(), "http://"+testkit.WaitForAddr(t, m).String())
	_, err := client.Echo(context.Background(), connect.NewRequest(&testv1.EchoRequest{Message: "hi"}))
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func newSalutationSlot(_ context.Context, s *salutation) (connect.Interceptor, error) { //nolint:ireturn // a slot constructor returns the interceptor interface
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			resp, err := next(ctx, req)
			if err == nil {
				resp.Header().Set("X-Salutation", strings.TrimSpace(s.prefix))
			}
			return resp, err
		}
	}), nil
}

func TestSlots_ConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = loopbackHost
			c.Port = 0
		},
		connectmod.WithSlot(connectmod.SlotUser, newSalutationSlot),
		connectmod.WithService(echoService),
	)

	// The provider is listed after its consumer: order comes from the signature.
	testkit.NewRuntimeHarness(t, m, lakta.Provide(newSalutation))

	resp, err := echo(t, "http://"+testkit.WaitForAddr(t, m).String(), "hi")
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "Hey", resp.Header().Get("X-Salutation"))
}

func TestSlots_ConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	err := lakta.NewRuntime(connectmod.NewModule(connectmod.WithSlot(connectmod.SlotUser, newSalutationSlot))).Validate()
	testza.AssertTrue(t, stderrors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "salutation")
}

// The last WithSlot wins, so a replaced constructor's dependencies are not required.
func TestSlots_ReplacedConstructorDependenciesAreDropped(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		connectmod.WithSlot(connectmod.SlotAuth, func(*salutation) rejectAll { return rejectAll{} }),
		connectmod.WithSlot(connectmod.SlotAuth, rejectAllSlot()),
	)
	testza.AssertNil(t, lakta.NewRuntime(m).Validate())
}

func TestRequiredSlots_NilFactoryFailsInit(t *testing.T) {
	t.Parallel()

	for name, factory := range map[string]any{
		"untyped": nil,
		"typed":   connectmod.InterceptorFactory(nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := runInit(t,
				connectmod.WithRequiredSlots(connectmod.SlotValidate),
				connectmod.WithSlot(connectmod.SlotValidate, factory),
				connectmod.WithService(echoService),
			)
			testza.AssertNotNil(t, err)
			testza.AssertContains(t, err.Error(), "required")
		})
	}
}

func TestWithSlot_RejectsOtherShapes(t *testing.T) {
	t.Parallel()

	for name, factory := range map[string]any{
		"not a function": rejectAll{},
		"variadic":       func(...string) connect.Interceptor { return rejectAll{} },
		"wrong result":   newSalutation,
		"no result":      func() {},
		"extra result":   func() (connect.Interceptor, string, error) { return rejectAll{}, "", nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				testza.AssertContains(t, fmt.Sprint(recover()), "connect.WithSlot")
			}()
			connectmod.WithSlot(connectmod.SlotAuth, factory)
		})
	}
}
