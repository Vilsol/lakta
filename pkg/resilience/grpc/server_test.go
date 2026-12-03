package resgrpc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpchealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func local(c *grpcserver.Config) {
	c.Host = "127.0.0.1"
	c.Port = 0
}

//nolint:ireturn // returns the generated gRPC client interface, which is the usable test handle
func dialModule(t *testing.T, server *grpcserver.Module) grpchealth.HealthClient {
	t.Helper()

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, server).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return grpchealth.NewHealthClient(conn)
}

func TestWithSlot_PolicyModuleListedAfterTheServer(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(local,
		grpcserver.WithService(&grpchealth.Health_ServiceDesc, &okHealthServer{}),
		grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New(policyAPI)),
		grpcserver.WithRequiredSlots(grpcserver.SlotLimits),
	)
	testkit.NewRuntimeHarness(t, server, policy.NewModule(policy.WithPolicy(policyAPI, ratelimiter.NewBursty[any](2, time.Minute))))

	client := dialModule(t, server)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, codes.OK, watch(t, client))

	// Both kinds draw on the same limiter, and the error boundary outside
	// the slot renders the rejection like any other AppError.
	_, err = client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.ResourceExhausted, status.Code(err))
	testza.AssertEqual(t, "rate limit exceeded", status.Convert(err).Message())
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), errorInfoReason(err))
	testza.AssertEqual(t, codes.ResourceExhausted, watch(t, client))
}

func TestWithSlot_RejectionsThroughTheErrorBoundary(t *testing.T) {
	t.Parallel()

	breaker := circuitbreaker.NewBuilder[any]().WithFailureThreshold(1).Build()
	breaker.Open()

	tests := map[string]struct {
		policy failsafe.Policy[any]
		code   codes.Code
		reason apperrors.Code
	}{
		"open breaker": {breaker, codes.Unavailable, apperrors.CodeUnavailable},
		"timeout":      {timeout.New[any](20 * time.Millisecond), codes.DeadlineExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := grpcserver.NewModule(local,
				grpcserver.WithService(&grpchealth.Health_ServiceDesc, &okHealthServer{}),
				grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New(policyAPI)),
			)
			testkit.NewRuntimeHarness(t, server, policy.NewModule(policy.WithPolicy(policyAPI, tt.policy)))

			_, err := dialModule(t, server).Check(t.Context(), &grpchealth.HealthCheckRequest{Service: slowService})
			testza.AssertEqual(t, tt.code, status.Code(err))
			testza.AssertEqual(t, string(tt.reason), errorInfoReason(err))
		})
	}
}

func TestWithTapHandle_PolicyModuleListedAfterTheServer(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(local,
		grpcserver.WithService(&grpchealth.Health_ServiceDesc, &okHealthServer{}),
		grpcserver.WithTapHandle(resgrpc.NewServerInHandle(policyAPI)),
	)
	testkit.NewRuntimeHarness(t, server, policy.NewModule(policy.WithPolicy(policyAPI, ratelimiter.NewBursty[any](1, time.Minute))))

	client := dialModule(t, server)

	_, err := client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertNoError(t, err)

	// Outside the pipeline nothing renders an AppError, so the handle answers
	// with the same status itself.
	_, err = client.Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertEqual(t, codes.ResourceExhausted, status.Code(err))
	testza.AssertEqual(t, "rate limit exceeded", status.Convert(err).Message())
	testza.AssertEqual(t, string(apperrors.CodeResourceExhausted), errorInfoReason(err))
}

func TestClientSlot_PolicyModuleListedAfterTheClient(t *testing.T) {
	t.Parallel()

	upstream := &flakyHealthServer{}
	server := grpcserver.NewModule(local, grpcserver.WithService(&grpchealth.Health_ServiceDesc, upstream))
	testkit.NewRuntimeHarness(t, server)

	// Innermost, so it sees every attempt the policy makes.
	var deadlines []time.Time
	attempts := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		deadline, _ := ctx.Deadline()
		deadlines = append(deadlines, deadline)
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	clients := make(chan grpchealth.HealthClient, 1)
	client := grpcclient.NewModule(
		func(c *grpcclient.Config) {
			c.Target = testkit.WaitForAddr(t, server).String()
			c.Insecure = true
		},
		grpcclient.WithClient(grpchealth.NewHealthClient),
		grpcclient.WithUnaryInterceptor(attempts),
		grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient(policyUpstream)),
	)
	testkit.NewRuntimeHarness(t, client,
		policy.NewModule(policy.WithPolicy(policyUpstream, retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build())),
		lakta.Provide(func(c grpchealth.HealthClient) *flakyHealthServer {
			clients <- c
			return upstream
		}),
	)

	resp, err := (<-clients).Check(t.Context(), &grpchealth.HealthCheckRequest{})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, grpchealth.HealthCheckResponse_SERVING, resp.GetStatus())
	testza.AssertEqual(t, int32(2), upstream.calls.Load())

	// The client's deadline slot is inside the policy: one deadline per attempt.
	testza.AssertLen(t, deadlines, 2)
	testza.AssertFalse(t, deadlines[0].IsZero())
	testza.AssertTrue(t, deadlines[1].After(deadlines[0]))
}

func TestWithSlot_MissingPolicyModuleFailsValidate(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(grpcserver.WithSlot(grpcserver.SlotLimits, resgrpc.New(policyAPI)))
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(server).Validate(), lakta.ErrUnmetDependency))

	client := grpcclient.NewModule(grpcclient.WithSlot(lakta.ClientSlotResilience, resgrpc.NewClient(policyUpstream)))
	testza.AssertTrue(t, errors.Is(lakta.NewRuntime(client).Validate(), lakta.ErrUnmetDependency))
}
