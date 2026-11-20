package authconnect_test

import (
	"context"
	stderrors "errors"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	authconnect "github.com/Vilsol/lakta/pkg/auth/connect"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
)

// denyProcedure rejects one procedure, unary or streamed, and counts the calls it saw.
type denyProcedure struct {
	procedure string
	calls     *atomic.Int32
}

func (d denyProcedure) check(procedure string) error {
	if d.calls != nil {
		d.calls.Add(1)
	}
	if procedure == d.procedure {
		return connect.NewError(connect.CodePermissionDenied, nil)
	}
	return nil
}

func (d denyProcedure) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if err := d.check(req.Spec().Procedure); err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (denyProcedure) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (d denyProcedure) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if err := d.check(conn.Spec().Procedure); err != nil {
			return err
		}
		return next(ctx, conn)
	}
}

// fakeAuthorizer denies privateRPC in the authz slot and counts Mounted calls.
type fakeAuthorizer struct {
	mounted atomic.Int32
}

func (f *fakeAuthorizer) Slot() any { return denyProcedure{procedure: privateRPC} }

func (f *fakeAuthorizer) Mounted(context.Context, []connectmod.MountedService) error {
	f.mounted.Add(1)
	return nil
}

type publicFake struct {
	fakeAuthorizer
}

func (*publicFake) IsPublic(p string) bool { return p == publicRPC }

// rules is the dependency of ruleAuthorizer's interceptor.
type rules struct{ denied string }

func newRules() *rules { return &rules{denied: privateRPC} }

// ruleAuthorizer's authz interceptor is a constructor taking *rules from DI.
type ruleAuthorizer struct {
	fakeAuthorizer
}

func (*ruleAuthorizer) Slot() any {
	return func(r *rules) connect.Interceptor { return denyProcedure{procedure: r.denied} }
}

func TestWithAuthorizer_FillsAuthAuthzAndMountedHook(t *testing.T) {
	t.Parallel()

	a := &publicFake{}
	e := startWith(t, true, authconnect.WithAuthorizer(a))

	got, err := call(t, e.base, publicRPC, "")
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "anonymous", got)

	_, err = call(t, e.base, privateRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	_, err = call(t, e.base, privateRPC, e.token())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	testza.AssertEqual(t, int32(1), a.mounted.Load())
}

func TestWithAuthorizer_WithoutIsPublicEveryProcedureNeedsAToken(t *testing.T) {
	t.Parallel()

	e := startWith(t, true, authconnect.WithAuthorizer(&fakeAuthorizer{}))

	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
}

func TestWithAuthorizer_AppendsToWhatTheSlotsHold(t *testing.T) {
	t.Parallel()

	var before, after atomic.Int32
	e := startWith(t, true,
		connectmod.WithSlot(connectmod.SlotAuth, denyProcedure{calls: &before}),
		connectmod.WithSlot(connectmod.SlotAuthz, denyProcedure{procedure: publicRPC}),
		authconnect.WithAuthorizer(&publicFake{}),
		connectmod.WithSlot(connectmod.SlotAuth, denyProcedure{calls: &after}),
	)

	// The authz entry set before the authorizer still runs.
	_, err := call(t, e.base, publicRPC, "")
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	// The token check sits between the two other auth entries: only the first sees a rejected call.
	_, err = call(t, e.base, privateRPC, "")
	testza.AssertEqual(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	testza.AssertEqual(t, int32(2), before.Load())
	testza.AssertEqual(t, int32(1), after.Load())

	_, err = call(t, e.base, privateRPC, e.token())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

func TestWithAuthorizer_SlotConstructorReceivesDependencies(t *testing.T) {
	t.Parallel()

	// The rules are listed after the server: the constructor's parameter orders them.
	e := startModules(t, true, []lakta.Module{lakta.Provide(newRules)}, authconnect.WithAuthorizer(&ruleAuthorizer{}))

	_, err := call(t, e.base, privateRPC, e.token())
	testza.AssertEqual(t, connect.CodePermissionDenied, connect.CodeOf(err))

	got, err := call(t, e.base, publicRPC, e.token())
	testza.AssertNoError(t, err)
	testza.AssertContains(t, got, "user-1")
}

func TestWithAuthorizer_SlotConstructorMissingDependencyFailsValidate(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(authconnect.WithAuthorizer(&ruleAuthorizer{}, authconnect.WithRegistry(&verifier.Registry{})))
	err := lakta.NewRuntime(m).Validate()
	testza.AssertTrue(t, stderrors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "rules")
}

func TestWithAuthorizer_NilWithRequiredSlotsFailsInit(t *testing.T) {
	t.Parallel()

	m := connectmod.NewModule(
		func(c *connectmod.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		authconnect.WithAuthorizer(nil),
		connectmod.WithRequiredSlots(connectmod.SlotAuth, connectmod.SlotAuthz),
	)
	err := lakta.NewRuntime(m).RunContext(t.Context())
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "required pipeline slots are empty: auth, authz")
}
