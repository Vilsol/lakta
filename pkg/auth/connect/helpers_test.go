package authconnect_test

import (
	"io"
	"log/slog"
	"testing"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func slogJSON(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil))
}

// The test handlers are built by hand; the server's mounted hook only reports
// services the protobuf registry knows, so their descriptors are registered here.
func TestMain(m *testing.M) {
	str := new(".google.protobuf.StringValue")

	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       new("authconnect_test.proto"),
		Package:    new("test"),
		Syntax:     new("proto3"),
		Dependency: []string{"google/protobuf/wrappers.proto"},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{Name: new("Svc"), Method: []*descriptorpb.MethodDescriptorProto{
				{Name: new("Private"), InputType: str, OutputType: str},
				{Name: new("Public"), InputType: str, OutputType: str},
				{Name: new("Stream"), InputType: str, OutputType: str, ServerStreaming: new(true)},
			}},
			{Name: new("Health"), Method: []*descriptorpb.MethodDescriptorProto{
				{Name: new("Check"), InputType: str, OutputType: str},
			}},
		},
	}, protoregistry.GlobalFiles)
	if err != nil {
		panic(err)
	}
	if err := protoregistry.GlobalFiles.RegisterFile(file); err != nil {
		panic(err)
	}

	m.Run()
}
