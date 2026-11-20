package connect

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestWithoutEmptyServices_OnlyDropsServicesWithNoRPCs(t *testing.T) {
	t.Parallel()

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    new("probe.proto"),
		Package: new("probe.v1"),
		Syntax:  new("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: new("Empty")},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{Name: new("NoRPCs")},
			{Name: new("OneRPC"), Method: []*descriptorpb.MethodDescriptorProto{{
				Name: new("Do"), InputType: new(".probe.v1.Empty"), OutputType: new(".probe.v1.Empty"),
			}}},
		},
	}, nil)
	testza.AssertNil(t, err)

	const emptyPath, usedPath = "/probe.v1.NoRPCs/", "/probe.v1.OneRPC/"

	mounted := []MountedService{
		{Path: emptyPath, Descriptor: file.Services().Get(0)},
		{Path: usedPath, Descriptor: file.Services().Get(1)},
	}

	// A service with RPCs that did not take the chain stays reported.
	testza.AssertEqual(t, []string{usedPath}, withoutEmptyServices([]string{emptyPath, usedPath}, mounted))
}
