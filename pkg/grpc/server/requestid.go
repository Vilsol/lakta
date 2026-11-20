package grpcserver

import (
	"context"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/google/uuid"
	"github.com/oklog/ulid/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// RequestIDMetadataKey carries the request ID in request metadata and in
// response headers. It is the X-Request-Id header of the HTTP transports.
const RequestIDMetadataKey = "x-request-id"

// requestIDInterceptors accepts an inbound x-request-id only when it is a UUID
// or ULID (anything else could smuggle log-injection payloads), otherwise
// generates a ULID. The ID goes into ctx (read it with lakta.RequestID), the
// ctx logger and the response headers, which grpc-go sends with a failed call
// too.
func requestIDInterceptors() Interceptors {
	return Interceptors{
		Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			id := resolveRequestID(ctx)
			// Fails only once headers are on the wire, which nothing this far out has done.
			_ = grpc.SetHeader(ctx, metadata.Pairs(RequestIDMetadataKey, id))

			return handler(lakta.WithRequestID(ctx, id), req)
		},
		Stream: func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			id := resolveRequestID(ss.Context())
			_ = ss.SetHeader(metadata.Pairs(RequestIDMetadataKey, id))

			return handler(srv, &contextServerStream{ServerStream: ss, ctx: lakta.WithRequestID(ss.Context(), id)})
		},
	}
}

func resolveRequestID(ctx context.Context) string {
	if inbound := metadata.ValueFromIncomingContext(ctx, RequestIDMetadataKey); len(inbound) > 0 && validRequestID(inbound[0]) {
		return inbound[0]
	}
	return ulid.Make().String()
}

func validRequestID(s string) bool {
	if len(s) == 36 { //nolint:mnd // canonical UUID text length
		_, err := uuid.Parse(s)
		return err == nil
	}
	_, err := ulid.ParseStrict(s)
	return err == nil
}
