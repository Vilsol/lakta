package resgrpc_test

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	resgrpc "github.com/Vilsol/lakta/pkg/resilience/grpc"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"google.golang.org/grpc"
	grpchealth "google.golang.org/grpc/health/grpc_health_v1"
)

const (
	// Limits no benchmark loop reaches, so every request is let through.
	benchRatePerSecond = 1_000_000_000
	benchMaxConcurrent = 1000
)

func benchRateLimit() *policy.RateLimitConfig {
	return &policy.RateLimitConfig{Max: benchRatePerSecond, Period: time.Second}
}

func benchBulkhead() *policy.BulkheadConfig {
	return &policy.BulkheadConfig{MaxConcurrent: benchMaxConcurrent}
}

// limitsCall returns a unary call through resgrpc.New for the policy pc
// describes, the way the gRPC server module builds it for SlotLimits.
func limitsCall(tb testing.TB, pc policy.PolicyConfig) func() error {
	tb.Helper()

	policies, err := pc.Build()
	testza.AssertNil(tb, err)

	ctx := lakta.NewContext(context.Background())
	testza.AssertNil(tb, lakta.InitModule(ctx, policy.NewModule(policy.WithPolicy(policyAPI, policies...))))

	values, err := lakta.NewConstructor(resgrpc.New(policyAPI)).Call(ctx)
	testza.AssertNil(tb, err)

	entry, ok := lakta.As[resgrpc.Interceptors](values[0])
	testza.AssertTrue(tb, ok)

	req := &grpchealth.HealthCheckRequest{}
	resp := &grpchealth.HealthCheckResponse{}
	info := &grpc.UnaryServerInfo{FullMethod: grpchealth.Health_Check_FullMethodName}
	handler := grpc.UnaryHandler(func(context.Context, any) (any, error) { return resp, nil })

	return func() error {
		_, err := entry.Unary(ctx, req, info, handler)
		return err //nolint:wrapcheck // the caller only asks whether the call was let through
	}
}

// BenchmarkLimits is what a policy in SlotLimits adds to a unary call it lets
// through: the interceptor called directly around a handler that does nothing.
func BenchmarkLimits(b *testing.B) {
	policies := map[string]policy.PolicyConfig{
		"rate_limit":              {RateLimit: benchRateLimit()},
		"bulkhead":                {Bulkhead: benchBulkhead()},
		"rate_limit_and_bulkhead": {RateLimit: benchRateLimit(), Bulkhead: benchBulkhead()},
	}

	for name, pc := range policies {
		b.Run(name, func(b *testing.B) {
			call := limitsCall(b, pc)

			b.ReportAllocs()
			for b.Loop() {
				if err := call(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Nearly all of it is failsafe-go running one execution through two policies
// (today 20); the add-on itself adds nothing to a call that is let through.
// A policy with more primitives costs more, and so may a failsafe-go upgrade.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_LimitsLetThrough(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const (
		runs   = 200
		budget = 22
	)

	call := limitsCall(t, policy.PolicyConfig{RateLimit: benchRateLimit(), Bulkhead: benchBulkhead()})
	allocs := testing.AllocsPerRun(runs, func() { _ = call() })
	testza.AssertTrue(t, allocs <= budget, "a call let through allocates %v times, budget %v", allocs, budget)

	// Every add-on asks this after every execution.
	asked := testing.AllocsPerRun(runs, func() { _, _ = policy.Rejection(nil) })
	testza.AssertEqual(t, 0.0, asked)
}
