package authconnect_test

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	authconnect "github.com/Vilsol/lakta/pkg/auth/connect"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// allowingPlain allows everything and has no optional interface.
type allowingPlain struct{}

func (allowingPlain) Authorize(context.Context, string) error { return nil }

// allowing implements the optional interfaces and allows everything.
type allowing struct{}

func (allowing) Authorize(context.Context, string) error { return nil }

func (allowing) AuthorizeContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

func (allowing) AuthorizeMessage(context.Context, string, any) error { return nil }

// endlessConn always has another message.
type endlessConn struct{ connect.StreamingHandlerConn }

func (endlessConn) Spec() connect.Spec { return connect.Spec{Procedure: streamRPC} }

func (endlessConn) Receive(any) error { return nil }

// Asking an authorizer costs a unary call nothing, with the optional
// interfaces or without. A stream whose messages are checked pays for the
// wrapper that checks them, once, however many messages it receives.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_AuthzInterceptor(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const (
		runs         = 200
		messages     = 10
		unaryBudget  = 0
		streamBudget = 1
	)

	msg := wrapperspb.String("")
	req := connect.NewRequest(msg)
	next := connect.UnaryFunc(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) { return nil, nil }) //nolint:nilnil // no answer needed
	receiving := connect.StreamingHandlerFunc(func(_ context.Context, conn connect.StreamingHandlerConn) error {
		for range messages {
			if err := conn.Receive(msg); err != nil {
				return err //nolint:wrapcheck // test double
			}
		}
		return nil
	})

	for name, interceptor := range map[string]connect.Interceptor{
		"plain":    authconnect.AuthzInterceptor(allowingPlain{}),
		"optional": authconnect.AuthzInterceptor(allowing{}),
	} {
		unary := interceptor.WrapUnary(next)
		allocs := testing.AllocsPerRun(runs, func() { _, _ = unary(context.Background(), req) })
		testza.AssertTrue(t, allocs <= unaryBudget, "%s: an authorized unary call allocates %v times, budget %v", name, allocs, unaryBudget)
	}

	stream := authconnect.AuthzInterceptor(allowing{}).WrapStreamingHandler(receiving)
	allocs := testing.AllocsPerRun(runs, func() { _ = stream(context.Background(), endlessConn{}) })
	testza.AssertTrue(t, allocs <= streamBudget, "an authorized stream of %d messages allocates %v times, budget %v", messages, allocs, streamBudget)
}
