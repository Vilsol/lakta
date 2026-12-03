package authgrpc_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	authgrpc "github.com/Vilsol/lakta/pkg/auth/grpc"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const scopeRead = "read"

// subjectHealthServer fails unless the call reached it authenticated.
type subjectHealthServer struct {
	healthpb.UnimplementedHealthServer
}

func (subjectHealthServer) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if err := authgrpc.RequireScope(ctx, scopeRead); err != nil {
		return nil, err //nolint:wrapcheck // test double
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (subjectHealthServer) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	if err := authgrpc.RequireScope(stream.Context(), scopeRead); err != nil {
		return err //nolint:wrapcheck // test double
	}
	return stream.Send(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}) //nolint:wrapcheck // test double
}

func verifierSettings() map[string]any {
	return map[string]any{
		"modules": map[string]any{"auth": map[string]any{"verifier": map[string]any{"default": map[string]any{
			"static_key":  map[string]any{"secret": testSecret, "profiles": []string{"test"}},
			"scope_claim": "scope",
		}}}},
	}
}

func TestWithSlot_VerifierListedAfterTheServer(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(
		func(c *grpcserver.Config) {
			c.Host = "127.0.0.1"
			c.Port = 0
		},
		grpcserver.WithService(&healthpb.Health_ServiceDesc, subjectHealthServer{}),
		grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New()),
		grpcserver.WithRequiredSlots(grpcserver.SlotAuth),
	)

	testkit.NewSlice(t, server, verifier.NewModule()).WithConfig(verifierSettings()).Start()

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, server).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := healthpb.NewHealthClient(conn)

	anonymous := t.Context()
	reader := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+signToken(t, []string{scopeRead}, nil))
	writer := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+signToken(t, []string{"write"}, nil))

	for ctx, want := range map[context.Context]codes.Code{
		anonymous: codes.Unauthenticated,
		reader:    codes.OK,
		writer:    codes.PermissionDenied,
	} {
		_, err := client.Check(ctx, &healthpb.HealthCheckRequest{})
		testza.AssertEqual(t, want, status.Code(err))

		stream, err := client.Watch(ctx, &healthpb.HealthCheckRequest{})
		testza.AssertNil(t, err)
		_, err = stream.Recv()
		testza.AssertEqual(t, want, status.Code(err))
	}
}

func TestWithSlot_MissingVerifierFailsValidate(t *testing.T) {
	t.Parallel()

	server := grpcserver.NewModule(grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New()))

	err := lakta.NewRuntime(server).Validate()
	testza.AssertTrue(t, errors.Is(err, lakta.ErrUnmetDependency))
	testza.AssertContains(t, err.Error(), "verifier.Registry")
}
