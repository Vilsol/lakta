package grpcserver_test

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func notesServiceDesc() *grpc.ServiceDesc {
	return &grpc.ServiceDesc{
		ServiceName: "notes.v1.NoteService",
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Get"}},
		Streams:     []grpc.StreamDesc{{StreamName: "Watch", ServerStreams: true}},
	}
}

type mountedProbe struct {
	services []grpcserver.MountedService
}

func (p *mountedProbe) hook(_ context.Context, services []grpcserver.MountedService) error {
	p.services = services
	return nil
}

func TestWithMountedHook_ReceivesEveryServedProcedure(t *testing.T) {
	t.Parallel()

	var probe mountedProbe
	testza.AssertNil(t, initError(t,
		func(c *grpcserver.Config) { c.HealthCheck = true },
		grpcserver.WithService(notesServiceDesc(), struct{}{}),
		grpcserver.WithMountedHook(probe.hook),
	))

	testza.AssertLen(t, probe.services, 2)

	own, notes := probe.services[0], probe.services[1]
	testza.AssertTrue(t, own.Exempt)
	testza.AssertEqual(t, []string{healthpb.Health_Check_FullMethodName, healthpb.Health_List_FullMethodName, healthpb.Health_Watch_FullMethodName},
		own.Procedures())
	testza.AssertFalse(t, notes.Exempt)
	testza.AssertEqual(t, []string{"/notes.v1.NoteService/Get", "/notes.v1.NoteService/Watch"}, notes.Procedures())
}

func TestWithMountedHook_ApplicationHealthServiceIsNotExempt(t *testing.T) {
	t.Parallel()

	var probe mountedProbe
	testza.AssertNil(t, initError(t,
		grpcserver.WithService(&healthpb.Health_ServiceDesc, funcHealthServer{}),
		grpcserver.WithMountedHook(probe.hook),
	))

	testza.AssertLen(t, probe.services, 1)
	testza.AssertFalse(t, probe.services[0].Exempt)
	testza.AssertEqual(t, healthpb.Health_ServiceDesc.ServiceName, probe.services[0].Descriptor.ServiceName)
}

func TestWithMountedHook_ErrorFailsInit(t *testing.T) {
	t.Parallel()

	errUncovered := errors.New("uncovered")
	ran := false

	err := initError(t,
		grpcserver.WithMountedHook(func(context.Context, []grpcserver.MountedService) error { return errUncovered }),
		grpcserver.WithMountedHook(func(context.Context, []grpcserver.MountedService) error {
			ran = true
			return nil
		}),
	)

	testza.AssertTrue(t, errors.Is(err, errUncovered))
	testza.AssertFalse(t, ran)
}
