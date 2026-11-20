package grpcserver_test

import (
	"context"
	"testing"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const createUserMethod = "/lakta.grpcserver.testmsg.Users/Create"

// userDescriptor describes `User{ email string [(validate).string.email] }`
// without a protoc step.
func userDescriptor(t *testing.T) protoreflect.MessageDescriptor { //nolint:ireturn // protoreflect exposes descriptors only as interfaces
	t.Helper()

	opts := &descriptorpb.FieldOptions{}
	proto.SetExtension(opts, validate.E_Field, &validate.FieldRules{
		Type: &validate.FieldRules_String_{String_: &validate.StringRules{WellKnown: &validate.StringRules_Email{Email: true}}},
	})

	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       new("lakta/grpcserver/testmsg.proto"),
		Syntax:     new("proto3"),
		Package:    new("lakta.grpcserver.testmsg"),
		Dependency: []string{"buf/validate/validate.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("User"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     new("email"),
				Number:   proto.Int32(1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				JsonName: new("email"),
				Options:  opts,
			}},
		}},
	}, protoregistry.GlobalFiles)
	testza.AssertNoError(t, err)

	return fd.Messages().ByName("User")
}

// createUser serves a Users.Create RPC taking a User, and calls it with the given email.
func createUser(t *testing.T, email string, options ...grpcserver.Option) error {
	t.Helper()

	user := userDescriptor(t)
	desc := &grpc.ServiceDesc{
		ServiceName: "lakta.grpcserver.testmsg.Users",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "Create",
			Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := dynamicpb.NewMessage(user)
				if err := dec(in); err != nil {
					return nil, err
				}
				return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: createUserMethod}, func(context.Context, any) (any, error) {
					return &emptypb.Empty{}, nil
				})
			},
		}},
	}

	m := grpcserver.NewModule(append([]grpcserver.Option{local, grpcserver.WithService(desc, struct{}{})}, options...)...)
	testkit.NewRuntimeHarness(t, m)

	conn, err := grpc.NewClient(testkit.WaitForAddr(t, m).String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	in := dynamicpb.NewMessage(user)
	in.Set(user.Fields().ByName("email"), protoreflect.ValueOfString(email))

	return conn.Invoke(t.Context(), createUserMethod, in, &emptypb.Empty{}) //nolint:wrapcheck // the test asserts on the status
}

func TestSlotValidate_RejectsInvalidMessagesByDefault(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, createUser(t, "a@b.com"))

	st := status.Convert(createUser(t, "not-an-email"))
	testza.AssertEqual(t, codes.InvalidArgument, st.Code())

	var violations []*errdetails.BadRequest_FieldViolation
	for _, detail := range st.Details() {
		if badRequest, ok := detail.(*errdetails.BadRequest); ok {
			violations = badRequest.GetFieldViolations()
		}
	}
	testza.AssertLen(t, violations, 1)
	testza.AssertEqual(t, "email", violations[0].GetField())
}

func TestSlotValidate_CanBeEmptied(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, createUser(t, "not-an-email", grpcserver.ReplaceSlot(grpcserver.SlotValidate)))
}
