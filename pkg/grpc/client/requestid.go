package grpcclient

import (
	"context"

	"github.com/Vilsol/lakta/pkg/lakta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// requestIDMetadataKey is grpcserver.RequestIDMetadataKey, repeated so that a
// binary with only clients does not link the server module.
const requestIDMetadataKey = "x-request-id"

// requestIDInterceptors forward the ID of the request being served
// (lakta.RequestID) as x-request-id metadata, replacing one the caller put
// there, so a lakta server downstream logs the same ID.
func requestIDInterceptors() Interceptors {
	return Interceptors{Unary: requestIDUnaryInterceptor, Stream: requestIDStreamInterceptor}
}

func requestIDUnaryInterceptor(
	ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
) error {
	return invoker(withOutgoingRequestID(ctx), method, req, reply, cc, opts...)
}

func requestIDStreamInterceptor( //nolint:ireturn // the signature of grpc.StreamClientInterceptor
	ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption,
) (grpc.ClientStream, error) {
	return streamer(withOutgoingRequestID(ctx), desc, cc, method, opts...)
}

func withOutgoingRequestID(ctx context.Context) context.Context {
	id := lakta.RequestID(ctx)
	if id == "" {
		return ctx
	}

	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		md = metadata.MD{}
	}
	md.Set(requestIDMetadataKey, id)

	return metadata.NewOutgoingContext(ctx, md)
}
